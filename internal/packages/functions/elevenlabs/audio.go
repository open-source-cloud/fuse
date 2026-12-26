package elevenlabs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultSpeechModel   = "eleven_v4"
	defaultMusicModel    = "music_v2_5"
	defaultEffectModel   = "eleven_text_to_sound_v3"
	defaultMaxCharacters = 5000
	// maxCharacters is about ten minutes of speech, which is as much as one answer should hold
	maxCharacters = 10000
	// maxSpeechAnswer has room for that as WAV in base64
	maxSpeechAnswer = 200 << 20
)

// formats are the files a function may write, and the names ElevenLabs has for them. Empty lets
// the model choose.
type formats map[string]string

var (
	speechFormats = formats{".mp3": "mp3_44100_128", ".wav": "wav_44100"}
	musicFormats  = formats{".mp3": ""}
)

var (
	errText      = errors.New("text is required")
	errVoice     = errors.New("voice is required: the function voices lists the IDs")
	errMax       = fmt.Errorf("maxCharacters must be from 1 to %d. Make a longer text in parts, and join them with fuse/pkg/media/audio", maxCharacters)
	errPrompt    = errors.New("prompt is required")
	errMusic     = errors.New("prompt is required, unless params has a composition_plan")
	errMusicTime = errors.New("duration must be from 3 to 600 seconds")
	errSoundTime = errors.New("duration must be from 0.5 to 30 seconds")
	errNoAudio   = errors.New("elevenlabs answered without audio")
)

// speech reads a text aloud, and tells when each part of it is said.
func (e *elevenLabsPkg) speech(ctx context.Context, input *workflow.FunctionInput) (map[string]any, error) {
	text := strings.TrimSpace(input.GetStr("text"))
	if text == "" {
		return nil, errText
	}
	voice := strings.TrimSpace(input.GetStr("voice"))
	if voice == "" {
		return nil, errVoice
	}
	limit, err := whole(input, "maxCharacters", defaultMaxCharacters)
	if err != nil {
		return nil, err
	}
	if limit < 1 || limit > maxCharacters {
		return nil, errMax
	}
	if n := len([]rune(text)); n > limit {
		return nil, fmt.Errorf("the text has %d characters, more than maxCharacters (%d): nothing was made", n, limit)
	}
	length, err := whole(input, "captionLength", defaultCaptionLength)
	if err != nil {
		return nil, err
	}
	j, err := e.newJob(ctx, input, speechFormats)
	if err != nil {
		return nil, err
	}
	j.body["text"] = text
	j.body["model_id"] = orDefault(input, "model", defaultSpeechModel)

	res, err := j.send(ctx, http.MethodPost, "/v1/text-to-speech/"+url.PathEscape(voice)+"/with-timestamps", j.query, j.body)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Audio     []byte     `json:"audio_base64"`
		Alignment *alignment `json:"alignment"`
	}
	if err := readJSON(res, maxSpeechAnswer, &answer); err != nil {
		return nil, err
	}
	out, err := j.save(ctx, res.Header, answer.Audio)
	if err != nil {
		return nil, err
	}
	words := answer.Alignment.words()
	out["captions"] = captions(words, length)
	if len(words) > 0 {
		out["duration"] = seconds(words[len(words)-1].end)
	}
	return out, nil
}

func (e *elevenLabsPkg) music(ctx context.Context, input *workflow.FunctionInput) (map[string]any, error) {
	j, err := e.newJob(ctx, input, musicFormats)
	if err != nil {
		return nil, err
	}
	j.body["model_id"] = orDefault(input, "model", defaultMusicModel)
	if prompt := strings.TrimSpace(input.GetStr("prompt")); prompt != "" {
		j.body["prompt"] = prompt
		if j.body["force_instrumental"], err = yes(input, "instrumental", true); err != nil {
			return nil, err
		}
		duration, given, err := decimal(input, "duration")
		if err != nil {
			return nil, err
		}
		if given {
			if duration < 3 || duration > 600 {
				return nil, errMusicTime
			}
			j.body["music_length_ms"] = int(math.Round(duration * 1000))
		}
	} else if j.body["composition_plan"] == nil {
		return nil, errMusic
	}
	return j.make(ctx, "/v1/music")
}

func (e *elevenLabsPkg) soundEffect(ctx context.Context, input *workflow.FunctionInput) (map[string]any, error) {
	prompt := strings.TrimSpace(input.GetStr("prompt"))
	if prompt == "" {
		return nil, errPrompt
	}
	j, err := e.newJob(ctx, input, speechFormats)
	if err != nil {
		return nil, err
	}
	j.body["text"] = prompt
	j.body["model_id"] = orDefault(input, "model", defaultEffectModel)
	if j.body["loop"], err = yes(input, "loop", false); err != nil {
		return nil, err
	}
	duration, given, err := decimal(input, "duration")
	if err != nil {
		return nil, err
	}
	if given {
		if duration < 0.5 || duration > 30 {
			return nil, errSoundTime
		}
		j.body["duration_seconds"] = duration
	}
	return j.make(ctx, "/v1/sound-generation")
}

// job is the making of one audio file.
type job struct {
	*client
	output string
	query  url.Values
	body   map[string]any
}

// newJob reads the inputs that every function that makes audio has. It looks at the place of the
// file first, so that nothing is paid for that cannot be saved.
func (e *elevenLabsPkg) newJob(ctx context.Context, input *workflow.FunctionInput, known formats) (*job, error) {
	c, err := e.newClient(input)
	if err != nil {
		return nil, err
	}
	output := strings.TrimSpace(input.GetStr("output"))
	format, ok := known[strings.ToLower(path.Ext(output))]
	if !ok {
		return nil, fmt.Errorf("output must end with %s", strings.Join(slices.Sorted(maps.Keys(known)), " or "))
	}
	if _, err := e.Files.Exists(ctx, output); err != nil {
		return nil, fmt.Errorf("output: %w", err)
	}
	params, err := apikit.Value(workflow.ParameterSchema{Name: "params", Type: apikit.TypeMap}, input.Get("params"))
	if err != nil {
		return nil, err
	}
	j := &job{client: c, output: output, query: url.Values{}, body: map[string]any{}}
	switch params := params.(type) {
	case map[string]any:
		maps.Copy(j.body, params)
	case map[string]string:
		for k, v := range params {
			j.body[k] = v
		}
	}
	if format != "" {
		j.query.Set("output_format", format)
	}
	return j, nil
}

// make asks for an audio file and saves it.
func (j *job) make(ctx context.Context, path string) (map[string]any, error) {
	res, err := j.send(ctx, http.MethodPost, path, j.query, j.body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	audio, err := cloud.ReadLimited(res.Body, res.ContentLength, j.Files.MaxSize())
	if err != nil {
		return nil, fmt.Errorf("read the answer of elevenlabs: %w", err)
	}
	return j.save(ctx, res.Header, audio)
}

func (j *job) save(ctx context.Context, header http.Header, audio []byte) (map[string]any, error) {
	if len(audio) == 0 {
		return nil, errNoAudio
	}
	file, err := j.Files.Put(ctx, j.output, audio)
	if err != nil {
		return nil, fmt.Errorf("save the audio: %w", err)
	}
	out := map[string]any{"file": file, "requestId": header.Get("request-id")}
	if credits, err := strconv.ParseFloat(header.Get("character-cost"), 64); err == nil {
		out["credits"] = int(math.Ceil(credits))
	}
	return out, nil
}

func orDefault(input *workflow.FunctionInput, name, def string) string {
	if v := strings.TrimSpace(input.GetStr(name)); v != "" {
		return v
	}
	return def
}

func whole(input *workflow.FunctionInput, name string, def int) (int, error) {
	v, err := apikit.Value(workflow.ParameterSchema{Name: name, Type: apikit.TypeInt}, input.Get(name))
	if n, ok := v.(int); ok {
		return n, err
	}
	return def, err
}

func yes(input *workflow.FunctionInput, name string, def bool) (bool, error) {
	v, err := apikit.Value(workflow.ParameterSchema{Name: name, Type: apikit.TypeBool}, input.Get(name))
	if err != nil || v == nil {
		return def, err
	}
	b, ok := v.(bool)
	if !ok {
		return def, fmt.Errorf("%s must be true or false", name)
	}
	return b, nil
}

// decimal reads a number, and tells if it was given.
func decimal(input *workflow.FunctionInput, name string) (float64, bool, error) {
	v, err := apikit.Value(workflow.ParameterSchema{Name: name, Type: apikit.TypeFloat}, input.Get(name))
	if err != nil || v == nil {
		return 0, false, err
	}
	switch n := v.(type) {
	case float64:
		return n, true, nil
	case int:
		return float64(n), true, nil
	default:
		return 0, false, fmt.Errorf("%s must be a number", name)
	}
}
