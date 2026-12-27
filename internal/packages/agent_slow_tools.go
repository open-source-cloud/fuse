package packages

import (
	"maps"
	"slices"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/fiscal"
	"github.com/open-source-cloud/fuse/internal/packages/functions/media"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ocr"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// slowTool says how a function that does not answer inline is offered to an agent (ADR-0071).
type slowTool struct {
	description string
	// inputs a model may fill. The others exist only when the node binds them.
	inputs []string
	// bind lists the inputs the node must bind, because they carry a credential or decide who is
	// asked or what runs. A tool without any can be offered through allowedTools alone.
	bind []string
	// restartable tools may be started again with the same execution id after a restart.
	restartable bool
}

// slowTools lists the slow functions an agent may use. All are opt-in.
var slowTools = map[string]slowTool{
	system.SleepFullFunctionID: {
		description: "Stop and go on after some time, up to 720h. Nothing else happens until then.",
		inputs:      []string{"duration", "reason"},
	},
	system.WaitFullFunctionID: {
		description: "Stop until an outside event arrives and return its data, or timedOut when timeout passes first.",
		inputs:      []string{"timeout"},
	},
	system.SubWorkflowFullFunctionID: {
		description: "Run a workflow and return its output when it ends.",
		inputs:      []string{"input"},
		bind:        []string{"schemaId"},
	},
	approval.RequestFullFunctionID: {
		description: "Ask a person to approve something and return their decision. Ask before the action, not after it.",
		inputs:      []string{"title", "message", "expiresIn"},
		bind:        []string{"approvers"},
		restartable: true, // the same execution id finds the request it already made
	},
	ocr.PackageID + "/" + ocr.TesseractFunctionID: {
		description: "Read the text of a scanned PDF or an image.",
		inputs:      []string{"file", "pages", "languages", "layout"},
		restartable: true,
	},
	ocr.PackageID + "/" + ocr.DatalabFunctionID: {
		description: "Read a scanned PDF or an image as Markdown.",
		inputs:      []string{"file", "pages", "mode"},
		bind:        []string{"apiKey"},
		restartable: true,
	},
	ocr.PackageID + "/" + ocr.DatalabExtractFunctionID: {
		description: "Extract data from a PDF or an image, following a JSON Schema.",
		inputs:      []string{"file", "pages", "schema", "mode"},
		bind:        []string{"apiKey"},
		restartable: true,
	},
	media.PackageID + "/" + media.InfoFunctionID: {
		description: "Tell what a video, audio or image file is: length, size and whether it has sound.",
		inputs:      []string{"file"},
		restartable: true,
	},
	media.PackageID + "/" + media.RenderFunctionID: {
		description: "Make an MP4 video from clips and images, with voice, music and captions.",
		inputs: []string{
			"scenes", "output", "aspect", "resolution", "fps", "fit", "motion", "background", "transition", "transitionDuration",
			"voice", "music", "musicVolume", "ducking", "loudness", "captions", "captionStyle", "logo", "logoPosition", "logoWidth",
		},
		restartable: true,
	},
	media.PackageID + "/" + media.AnimateFunctionID: {
		description: "Make an animated MP4 without sound from the texts, images and numbers in data, or from an HTML page.",
		inputs:      []string{"output", "template", "html", "data", "files", "duration", "aspect", "resolution", "fps", "blur"},
		restartable: true,
	},
	media.PackageID + "/" + media.AudioFunctionID: {
		description: "Join, cut and convert sounds, or take the sound of a video.",
		inputs:      []string{"files", "output", "loudness", "channels", "sampleRate"},
		restartable: true,
	},
	media.PackageID + "/" + media.FrameFunctionID: {
		description: "Save one frame of a video as an image.",
		inputs:      []string{"file", "output", "at", "width", "quality"},
		restartable: true,
	},
	media.PackageID + "/" + media.ImageFunctionID: {
		description: "Resize, crop or convert an image, and put a logo on it.",
		inputs:      []string{"file", "output", "width", "height", "fit", "background", "quality", "logo", "logoPosition", "logoWidth"},
		restartable: true,
	},
	fiscal.PackageID + "/" + fiscal.ReadAnyXMLFunctionID: {
		description: "Read the invoices of an XML file of any layout.",
		inputs:      []string{"file"},
		restartable: true,
	},
}

// slowToolFor returns how a slow function is offered. A function that a worker takes answers when the
// worker is done, so it is slow whatever it does. Starting it again finds the task where it was left.
func slowToolFor(functionID string, fn *LoadedFunction) (slowTool, bool) {
	if tool, ok := slowTools[functionID]; ok || fn == nil || fn.Metadata == nil || fn.Metadata.Transport != pkgtransport.Pull {
		return tool, ok
	}
	return slowTool{
		description: "FUSE function " + functionID,
		inputs:      slices.Collect(maps.Keys(fn.Metadata.Input.Parameters)),
		restartable: true,
	}, true
}

// describe returns the descriptor of a slow tool without the bound inputs.
func (s slowTool) describe(functionID string, fn *LoadedFunction, bound map[string]struct{}) ai.ToolDescriptor {
	params := make([]workflow.ParameterSchema, 0, len(s.inputs))
	for name, p := range fn.Metadata.Input.Parameters {
		if _, isBound := bound[name]; !isBound && slices.Contains(s.inputs, name) {
			params = append(params, p)
		}
	}
	return withOutputs(ai.ToolDescriptor{
		FunctionID:  functionID,
		MangledName: ai.MangleToolName(functionID),
		Description: s.description,
		Parameters:  ai.ParameterSchemaToJSONSchema(params),
		OptIn:       true,
		Slow:        true,
		Restartable: s.restartable,
		Effect:      effectOf(functionID, fn),
	}, fn)
}
