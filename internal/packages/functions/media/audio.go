package media

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var (
	errNoFiles   = errors.New("files needs at least one file")
	errManyFiles = fmt.Errorf("files has more than %d files", maxScenes)
	errRate      = errors.New("sampleRate must be 8000, 16000, 22050, 24000, 44100 or 48000")
)

// audioFormats are the options that write each kind of file.
var audioFormats = map[string][]string{
	".mp3":  {"-c:a", "libmp3lame", "-b:a", "192k"},
	".m4a":  {"-c:a", "aac", "-b:a", "192k", "-movflags", "+faststart"},
	".wav":  {"-c:a", "pcm_s16le"},
	".flac": {"-c:a", "flac"},
	".ogg":  {"-c:a", "libopus", "-b:a", "128k"},
}

func audioMetadata() workflow.FunctionMetadata {
	return pdf.Metadata([]workflow.ParameterSchema{
		required("files", "[]any", "The sounds to join, in order, up to 100. Each is the key of an audio or a video, or an object with file and optional start (second), duration (seconds) and volume (0 to 2)"),
		required("output", "string", "Key to write to. It ends with .mp3, .m4a, .wav, .flac or .ogg, which decides the format"),
		pdf.Param("loudness", "float64", "Loudness in LUFS, -40 to -5, such as -14 for video sites or -16 for podcasts (default 0, which leaves it as it is)", 0),
		pdf.Param("channels", "int", "1 for mono or 2 for stereo (default 2)", 2),
		pdf.Param("sampleRate", "int", "In Hz (default 48000). Speech recognition often wants 16000 and one channel", sampleRate),
	}, []workflow.ParameterSchema{
		pdf.Param("file", "string", "Key the audio was written to", nil),
		pdf.Param("duration", "float64", "Seconds", nil),
		pdf.Param("size", "int", "Size in bytes", nil),
	})
}

type audioInput struct {
	File     string   `json:"file"`
	Start    seconds  `json:"start"`
	Duration seconds  `json:"duration"`
	Volume   *seconds `json:"volume"`
}

func audio(ctx context.Context, j *job, input *workflow.FunctionInput) (map[string]any, error) {
	key, ext, err := outputInput(input, ".mp3", ".m4a", ".wav", ".flac", ".ogg")
	if err != nil {
		return nil, err
	}
	target := 0.0
	if input.Get("loudness") != nil {
		if target, err = loudnessInput(input); err != nil {
			return nil, err
		}
	}
	options, err := audioOptions(input, ext)
	if err != nil {
		return nil, err
	}
	s, err := j.readTracks(ctx, input)
	if err != nil {
		return nil, err
	}
	if err := j.mix(ctx, s); err != nil {
		return nil, err
	}
	level, err := j.level(ctx, target)
	if err != nil {
		return nil, err
	}
	name := "out" + ext
	if err := j.runFFmpeg(ctx, slices.Concat([]string{"-i", mixFile, "-af", level}, options, []string{name})...); err != nil {
		return nil, err
	}
	out, err := j.save(ctx, name, key)
	if err != nil {
		return nil, err
	}
	out["duration"] = round(s.length)
	return out, nil
}

func audioOptions(input *workflow.FunctionInput, ext string) ([]string, error) {
	channels, err := optional(input, "channels", 2, 1, 2)
	if err != nil {
		return nil, err
	}
	rate, err := optional(input, "sampleRate", sampleRate, 8000, sampleRate)
	if err != nil {
		return nil, err
	}
	switch rate {
	case 8000, 16000, 22050, 24000, 44100, sampleRate:
	default:
		return nil, errRate
	}
	if ext == ".ogg" {
		rate = sampleRate // Opus always plays at this rate
	}
	return slices.Concat([]string{"-ac", strconv.Itoa(int(channels)), "-ar", strconv.Itoa(int(rate))}, audioFormats[ext]), nil
}

// readTracks puts the files one after the other.
func (j *job) readTracks(ctx context.Context, input *workflow.FunctionInput) (sound, error) {
	var s sound
	items := input.GetAnySliceOrDefault("files", nil)
	if len(items) == 0 {
		return s, errNoFiles
	}
	if len(items) > maxScenes {
		return s, errManyFiles
	}
	for i, item := range items {
		var in audioInput
		if key, ok := item.(string); ok {
			in.File = key
		} else if err := decode(item, &in); err != nil {
			return s, itemError("files", i, err)
		}
		t, err := j.readTrack(ctx, in)
		if err != nil {
			return s, itemError("files", i, err)
		}
		t.at = s.length
		s.length += t.length
		s.tracks = append(s.tracks, t)
	}
	if s.length > j.MaxDuration.Seconds() {
		return s, fmt.Errorf("the audio would have %.0f seconds, and the limit is %.0f (MEDIA_MAX_DURATION)", s.length, j.MaxDuration.Seconds())
	}
	return s, nil
}

func (j *job) readTrack(ctx context.Context, in audioInput) (track, error) {
	t := track{start: float64(in.Start), length: float64(in.Duration), volume: 1, fadeIn: declick, out: declick}
	var err error
	if in.Volume != nil {
		if t.volume, err = inRange("volume", float64(*in.Volume), 0, 2); err != nil {
			return t, err
		}
	}
	if t.src, err = j.fetchSound(ctx, "file", in.File); err != nil {
		return t, err
	}
	rest := t.src.duration - t.start
	if t.length == 0 {
		t.length = rest
	}
	if t.start < 0 || t.length <= 0 || rest <= 0 {
		return t, errEmptyScene
	}
	t.length = min(t.length, rest)
	return t, nil
}
