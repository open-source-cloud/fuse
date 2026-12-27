package packages

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/aws"
	"github.com/open-source-cloud/fuse/internal/packages/functions/azure"
	"github.com/open-source-cloud/fuse/internal/packages/functions/elevenlabs"
	"github.com/open-source-cloud/fuse/internal/packages/functions/email"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gcp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gdrive"
	"github.com/open-source-cloud/fuse/internal/packages/functions/higgsfield"
	"github.com/open-source-cloud/fuse/internal/packages/functions/http"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ocr"
	"github.com/open-source-cloud/fuse/internal/packages/functions/sftp"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/packages/functions/telegram"
	"github.com/open-source-cloud/fuse/internal/packages/functions/whatsapp"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Accounts of an agent (ADR-0116): a node binds one account, and its agent gets the functions of the package.

const (
	cloudflarePrefix = "fuse/pkg/cloudflare"
	resendPrefix     = "fuse/pkg/resend"
)

// ErrNoAccountTools is returned for an account that offers nothing to an agent.
var ErrNoAccountTools = errors.New("no function of the account can be an agent tool")

// accountPackage says how the functions of a package are offered with an account.
type accountPackage struct {
	// inputs carry the credential or decide where it is sent. A model never fills or sees one of them, also when
	// the node leaves it out.
	inputs []string
	// needs are the sets of inputs of which the node must bind one. Without them some packages would fall back to
	// the account of the engine itself.
	needs [][]string
	// reads are the functions that change nothing outside, next to the ones named get, list or search. Any other
	// one acts, also one that is added later and not listed here.
	reads []string
	// never are functions, or groups that end in a slash, that no agent gets with an account.
	never []string
	// saves are the functions whose input file, or output, is where they save what they read.
	saves []string
	// async functions answer later, so the engine runs them.
	async []string
}

var accountPackages = map[string]accountPackage{
	email.PackageID: {
		inputs: []string{"host", "port", "security", "username", "password", "driver", "apiKey", "apiToken", "accountId"},
		needs:  [][]string{{"host"}, {"apiKey"}, {"apiToken"}},
		never:  []string{"parse"}, // needs no account, so it is a tool already
	},
	resendPrefix: {
		inputs: []string{"apiKey"},
		reads:  []string{"api/usage", "emails/metrics"},
		// They hand out access to the account, or send its events elsewhere.
		never: []string{"api-keys/", "webhooks/"},
	},
	whatsapp.PackageID: {
		inputs: []string{"token"},
		reads:  []string{"download-media"},
		never:  []string{"connect"},
		saves:  []string{"download-media"},
	},
	telegram.PackageID: {
		inputs: []string{"token"},
		reads:  []string{"download-file"},
		never:  []string{"set-webhook", "delete-webhook"},
		saves:  []string{"download-file"},
	},
	gdrive.PackageID: {
		inputs: []string{"clientId", "clientSecret", "refreshToken", "serviceAccountJson", "subject"},
		needs:  [][]string{{"serviceAccountJson"}, {"clientId", "clientSecret", "refreshToken"}},
		saves:  []string{"get"},
	},
	aws.PackageID: {
		inputs: []string{"accessKeyId", "secretAccessKey", "sessionToken", "region", "endpoint", "forcePathStyle"},
		needs:  [][]string{{"accessKeyId", "secretAccessKey"}},
		reads:  []string{"s3-get", "s3-list"},
		saves:  []string{"s3-get"},
	},
	gcp.PackageID: {
		inputs: []string{"serviceAccountJson"},
		needs:  [][]string{{"serviceAccountJson"}},
		reads:  []string{"storage-get", "storage-list"},
		saves:  []string{"storage-get"},
	},
	azure.PackageID: {
		inputs: []string{"accountKey", "accountName", "accountUrl", "connectionString", "namespace"},
		needs:  [][]string{{"connectionString"}, {"accountKey"}},
		reads:  []string{"blob-get", "blob-list"},
		saves:  []string{"blob-get"},
	},
	cloudflarePrefix: {
		inputs: []string{"apiToken", "accountId", "accessKeyId", "secretAccessKey", "jurisdiction"},
		reads: []string{
			"agent-memory/recall", "ai-search/chat", "ai/embed", "ai/to-markdown", "ai/web-search", "analytics/graphql", "analytics/sql",
			"basin-sql/query", "browser/accessibility-tree", "browser/content", "browser/crawl-get", "browser/json", "browser/links",
			"browser/markdown", "browser/pdf", "browser/scrape", "browser/screenshot", "browser/snapshot", "flagship/evaluate",
			"images/download", "url-scanner/result", "url-scanner/screenshot", "vectorize/query", "workflows/status", "stream/get",
		},
		never: []string{"turnstile/"},
		saves: []string{
			"browser/accessibility-tree", "browser/content", "browser/crawl-get", "browser/json", "browser/links", "browser/markdown",
			"browser/pdf", "browser/run", "browser/scrape", "browser/screenshot", "browser/script", "browser/snapshot", "images/download",
			"kv/get", "r2/get", "url-scanner/screenshot",
		},
	},
	sftp.PackageID: {
		inputs: []string{"host", "hostKey", "port", "username", "password", "privateKey", "passphrase"},
		needs:  [][]string{{"password"}, {"privateKey"}},
		saves:  []string{"get"},
	},
	sqlpkg.PackageID: {
		inputs: []string{"dsn", "driver", "readOnly"},
		reads:  []string{sqlpkg.QueryFunctionID, sqlpkg.FindRowsFunctionID},
		async:  []string{sqlpkg.LoadRowsFunctionID},
	},
	elevenlabs.PackageID: {
		inputs: []string{"apiKey"},
		reads:  []string{elevenlabs.VoicesFunctionID},
		saves:  []string{elevenlabs.SpeechFunctionID, elevenlabs.MusicFunctionID, elevenlabs.SoundEffectFunctionID},
		async:  []string{elevenlabs.SpeechFunctionID, elevenlabs.MusicFunctionID, elevenlabs.SoundEffectFunctionID, elevenlabs.VoicesFunctionID},
	},
	higgsfield.PackageID: {
		inputs: []string{"apiKey"},
		reads:  []string{higgsfield.EstimateFunctionID},
		saves:  []string{higgsfield.GenerateFunctionID},
		async:  []string{higgsfield.EstimateFunctionID, higgsfield.GenerateFunctionID},
	},
	ocr.PackageID: {
		inputs: []string{"apiKey"},
		reads:  []string{ocr.DatalabFunctionID, ocr.DatalabExtractFunctionID},
		never:  []string{ocr.TesseractFunctionID}, // as email/parse
		saves:  []string{ocr.DatalabFunctionID},
		async:  []string{ocr.DatalabFunctionID, ocr.DatalabExtractFunctionID},
	},
}

// accountPackageOf returns the entry a function or a group of functions belongs to, and what follows its name.
func accountPackageOf(id string) (p accountPackage, name string, ok bool) {
	for prefix, entry := range accountPackages {
		if id == prefix {
			return entry, "", true
		}
		if rest, isIn := strings.CutPrefix(id, prefix+"/"); isIn {
			return entry, rest, true
		}
	}
	return accountPackage{}, "", false
}

// offers reports whether an agent may get a function at all.
func (p accountPackage) offers(name string) bool {
	return !slices.ContainsFunc(p.never, func(never string) bool {
		return name == never || (strings.HasSuffix(never, "/") && strings.HasPrefix(name, never))
	})
}

// readsOnly reports whether a function changes nothing outside.
func (p accountPackage) readsOnly(name string) bool {
	verb, _, _ := strings.Cut(name[strings.LastIndex(name, "/")+1:], "-")
	return verb == "get" || verb == "list" || verb == "search" || slices.Contains(p.reads, name)
}

// AccountTools returns the functions that an account gives an agent. group is a package, such as
// fuse/pkg/email, or the start of several, such as fuse/pkg/resend, and bound are the inputs that the node
// fills in. A function that needs an input of the credential the node did not bind is left out.
func (a *AgentToolRegistry) AccountTools(group string, bound []string) ([]ai.AccountTool, error) {
	entry, _, ok := accountPackageOf(group)
	if !ok {
		return nil, fmt.Errorf("%w: %s takes no account that an agent may use", ErrNoAccountTools, group)
	}
	if len(entry.needs) > 0 && !slices.ContainsFunc(entry.needs, func(set []string) bool { return containsAll(bound, set) }) {
		sets := make([]string, 0, len(entry.needs))
		for _, set := range entry.needs {
			sets = append(sets, strings.Join(set, " and "))
		}
		return nil, fmt.Errorf("%w: %s needs %s bound", ErrNoAccountTools, group, strings.Join(sets, ", or "))
	}
	pkgs, err := a.registry.List()
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	var missing string
	var tools []ai.AccountTool
	for _, pkg := range pkgs {
		if pkg.ID != group && !strings.HasPrefix(pkg.ID, group+"/") {
			continue
		}
		for fullID, fn := range pkg.Functions {
			_, name, _ := accountPackageOf(fullID)
			if fn == nil || fn.Metadata == nil || !entry.offers(name) || !isExposableIgnoringDenylist(fn) || fn.Metadata.Transport != transport.Internal {
				continue
			}
			for input := range fn.Metadata.Input.Parameters {
				known[input] = true
			}
			if input := entry.unbound(fn, bound); input != "" {
				missing = fmt.Sprintf("%s needs %q bound", fullID, input)
				continue
			}
			tools = append(tools, entry.tool(fullID, strings.TrimPrefix(fullID, group+"/"), name, fn, bound))
		}
	}
	for _, input := range bound {
		if len(known) > 0 && !known[input] {
			return nil, fmt.Errorf("%s has no input %q to bind", group, input)
		}
	}
	if len(tools) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNoAccountTools, cmp.Or(missing, group+" has no functions here"))
	}
	slices.SortFunc(tools, func(x, y ai.AccountTool) int { return cmp.Compare(x.FunctionID, y.FunctionID) })
	return tools, nil
}

func containsAll(have, want []string) bool {
	return !slices.ContainsFunc(want, func(name string) bool { return !slices.Contains(have, name) })
}

// unbound returns an input of the credential that the function requires and the node left out.
func (p accountPackage) unbound(fn *LoadedFunction, bound []string) string {
	for _, input := range p.inputs {
		if schema, has := fn.Metadata.Input.Parameters[input]; has && schema.Required && !slices.Contains(bound, input) {
			return input
		}
	}
	return ""
}

func (p accountPackage) tool(fullID, inGroup, name string, fn *LoadedFunction, bound []string) ai.AccountTool {
	params := make([]workflow.ParameterSchema, 0, len(fn.Metadata.Input.Parameters))
	var binds []string
	for input, schema := range fn.Metadata.Input.Parameters {
		switch {
		case slices.Contains(bound, input):
			binds = append(binds, input)
		case !slices.Contains(p.inputs, input) && !slices.Contains(hiddenInputs(fullID), input):
			params = append(params, schema)
		}
	}
	slices.Sort(binds)
	tool := ai.AccountTool{Name: inGroup, Binds: binds, ToolDescriptor: withOutputs(ai.ToolDescriptor{
		FunctionID:  fullID,
		Description: "FUSE function " + fullID,
		Parameters:  ai.ParameterSchemaToJSONSchema(params),
		Repeatable:  fn.Metadata.Repeatable || p.readsOnly(name),
		Slow:        slices.Contains(p.async, name),
		Restartable: slices.Contains(p.async, name) && p.readsOnly(name),
		Effect:      effectOf(fullID, fn),
	}, fn)}
	if slices.Contains(p.saves, name) {
		tool.SavesTo = "file"
		if _, has := fn.Metadata.Input.Parameters["output"]; has {
			tool.SavesTo = "output"
		}
	}
	return tool
}

// effectOf says whether a call of the function changes something outside the engine, such as a message that is
// sent or a row that is written.
func effectOf(fullID string, fn *LoadedFunction) ai.Effect {
	switch fullID {
	case http.PackageID + "/" + http.HTTPFunctionID, cloudflarePrefix + "/api/request", resendPrefix + "/api/request":
		return ai.EffectByMethod
	case system.SubWorkflowFullFunctionID:
		return ai.EffectActs
	}
	if entry, name, ok := accountPackageOf(fullID); ok && entry.offers(name) {
		if entry.readsOnly(name) {
			return ai.EffectNone
		}
		return ai.EffectActs
	}
	// Imported functions and the ones of workers can do anything. Built-in functions of the other packages
	// compute, or read and write files of the engine.
	if fn.Metadata.Transport != transport.Internal && !fn.Metadata.Repeatable {
		return ai.EffectActs
	}
	return ai.EffectNone
}
