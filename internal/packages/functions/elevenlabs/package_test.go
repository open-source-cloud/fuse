package elevenlabs_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/elevenlabs"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	apiKey = "sk_secret"
	audio  = "ID3 the sound"
)

// sent is a request the package made.
type sent struct {
	call, format, key string
	body              map[string]any
}

// fake is an ElevenLabs that keeps the calls.
type fake struct {
	t      *testing.T
	server *httptest.Server
	store  *files.Store
	// said is what the voice says, one character every tenth of a second.
	said string
	// first are answers given before the real ones, as status and body.
	first []answer

	mu    sync.Mutex
	calls []sent
}

type answer struct {
	status int
	body   string
}

func newFake(t *testing.T, first ...answer) *fake {
	f := &fake{t: t, store: cloudtest.NewStore(), first: first}
	f.server = httptest.NewServer(f)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := sent{call: r.Method + " " + r.URL.Path, format: r.URL.Query().Get("output_format"), key: r.Header.Get("xi-api-key")}
	if r.Method == http.MethodPost {
		assert.NoError(f.t, json.NewDecoder(r.Body).Decode(&s.body))
	} else {
		s.call += "?" + r.URL.RawQuery
	}
	f.calls = append(f.calls, s)
	if len(f.first) > 0 {
		next := f.first[0]
		f.first = f.first[1:]
		w.Header().Set("Location", f.server.URL+"/elsewhere")
		w.WriteHeader(next.status)
		_, _ = io.WriteString(w, next.body)
		return
	}
	w.Header().Set("character-cost", "12")
	w.Header().Set("request-id", "req1")
	switch {
	case strings.HasSuffix(r.URL.Path, "/with-timestamps"):
		text := f.said
		if text == "" {
			text, _ = s.body["text"].(string)
		}
		f.speak(w, text)
	case r.URL.Path == "/v2/voices":
		_, _ = io.WriteString(w, `{"voices":[{"voice_id":"v1","name":"Ana","category":"premade","description":"Calm","labels":{"accent":"brazilian"},"preview_url":"https://example.com/a.mp3","samples":[]}],"has_more":false}`)
	default:
		_, _ = io.WriteString(w, audio)
	}
}

func (f *fake) speak(w http.ResponseWriter, text string) {
	said := []rune(text)
	characters, starts, ends := make([]string, len(said)), make([]float64, len(said)), make([]float64, len(said))
	for i, c := range said {
		characters[i], starts[i], ends[i] = string(c), float64(i)/10, float64(i+1)/10
	}
	assert.NoError(f.t, json.NewEncoder(w).Encode(map[string]any{
		"audio_base64": base64.StdEncoding.EncodeToString([]byte(audio)),
		"alignment":    map[string]any{"characters": characters, "character_start_times_seconds": starts, "character_end_times_seconds": ends},
	}))
}

// run executes a function and returns its output, or its error.
func (f *fake) run(function string, input map[string]any) (map[string]any, string) {
	f.t.Helper()
	data := map[string]any{"apiKey": apiKey, "output": "ads/sound.mp3"}
	for k, v := range input {
		data[k] = v
	}
	in, err := workflow.NewFunctionInputWith(data)
	require.NoError(f.t, err)
	done := make(chan workflow.FunctionOutput, 1)
	for _, fn := range elevenlabs.New(elevenlabs.Options{Files: f.store, BaseURL: f.server.URL, RetryEvery: time.Millisecond}).Functions {
		if fn.ID != function {
			continue
		}
		_, err := fn.Function(&workflow.ExecutionInfo{Input: in, Finish: func(out workflow.FunctionOutput) { done <- out }})
		require.NoError(f.t, err)
	}
	select {
	case out := <-done:
		if out.Status == workflow.FunctionError {
			return nil, out.Data["error"].(string)
		}
		return out.Data, ""
	case <-time.After(10 * time.Second):
		f.t.Fatal("the function did not end")
		return nil, ""
	}
}

func (f *fake) saved(key string) string {
	f.t.Helper()
	data, err := f.store.Get(f.t.Context(), key)
	require.NoError(f.t, err)
	return string(data)
}

func TestSpeech_SavesTheVoiceAndTellsWhenEachPartIsSaid(t *testing.T) {
	f := newFake(t)

	out, failed := f.run("speech", map[string]any{
		"text": " Oi. Tudo bem? ", "voice": "v1",
		"params": map[string]any{"voice_settings": map[string]any{"stability": 0.4}, "text": "not this"},
	})

	require.Empty(t, failed)
	assert.Equal(t, map[string]any{
		"file": "ads/sound.mp3", "credits": 12, "requestId": "req1", "duration": 1.3,
		"captions": []map[string]any{
			{"start": 0.0, "end": 0.4, "text": "Oi."},
			{"start": 0.4, "end": 1.7, "text": "Tudo bem?"},
		},
	}, out)
	assert.Equal(t, audio, f.saved("ads/sound.mp3"))
	assert.Equal(t, []sent{{
		call: "POST /v1/text-to-speech/v1/with-timestamps", format: "mp3_44100_128", key: apiKey,
		body: map[string]any{"text": "Oi. Tudo bem?", "model_id": "eleven_v4", "voice_settings": map[string]any{"stability": 0.4}},
	}}, f.calls)
}

func TestSpeech_SplitsTheCaptions(t *testing.T) {
	tests := map[string]struct {
		text   string
		length any
		want   []string
	}{
		"length":          {"one two three four", 8, []string{"one two", "three", "four"}},
		"one word each":   {"one two three", "1", []string{"one", "two", "three"}},
		"directions":      {"[whispers] Come <break time=\"1s\"/> in", nil, []string{"Come", "in"}},
		"no direction":    {"3 [ 4 and 1 < 2", nil, []string{"3 [ 4 and 1 < 2"}},
		"pause":           {"wait        now", nil, []string{"wait", "now"}},
		"quote":           {`He said "go!" and left`, nil, []string{`He said "go!"`, "and left"}},
		"without spaces":  {"今日は、いい天気です", 5, []string{"今日は、い", "い天気です"}},
		"number and unit": {"It costs 2.50 today", nil, []string{"It costs 2.50 today"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)

			out, failed := f.run("speech", map[string]any{"text": tt.text, "voice": "v1", "captionLength": tt.length})

			require.Empty(t, failed)
			said := out["captions"].([]map[string]any)
			got, end := make([]string, len(said)), 0.0
			for i, c := range said {
				got[i] = c["text"].(string)
				assert.GreaterOrEqual(t, c["start"], end)
				end = c["end"].(float64)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSpeech_WorksWithoutTimes(t *testing.T) {
	f := newFake(t, answer{http.StatusOK, `{"audio_base64":"` + base64.StdEncoding.EncodeToString([]byte(audio)) + `","alignment":null}`})

	out, failed := f.run("speech", map[string]any{"text": "Oi", "voice": "v1"})

	require.Empty(t, failed)
	assert.Equal(t, map[string]any{"file": "ads/sound.mp3", "requestId": "", "captions": []map[string]any{}}, out)
}

func TestMusic_SendsTheRequest(t *testing.T) {
	plan := map[string]any{"chunks": []any{}}
	tests := map[string]struct {
		input, want map[string]any
	}{
		"prompt": {
			map[string]any{"prompt": "calm piano", "duration": 12.5},
			map[string]any{"prompt": "calm piano", "music_length_ms": 12500.0, "force_instrumental": true, "model_id": "music_v2_5"},
		},
		"sung": {
			map[string]any{"prompt": "samba", "instrumental": "false", "model": "music_v2"},
			map[string]any{"prompt": "samba", "force_instrumental": false, "model_id": "music_v2"},
		},
		"plan": {
			map[string]any{"params": map[string]any{"composition_plan": plan}},
			map[string]any{"composition_plan": plan, "model_id": "music_v2_5"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)

			out, failed := f.run("music", tt.input)

			require.Empty(t, failed)
			assert.Equal(t, map[string]any{"file": "ads/sound.mp3", "credits": 12, "requestId": "req1"}, out)
			assert.Equal(t, audio, f.saved("ads/sound.mp3"))
			assert.Equal(t, []sent{{call: "POST /v1/music", key: apiKey, body: tt.want}}, f.calls)
		})
	}
}

func TestSoundEffect_SendsTheRequest(t *testing.T) {
	f := newFake(t)

	out, failed := f.run("soundEffect", map[string]any{"prompt": "door", "duration": 2, "loop": true, "output": "ads/door.wav"})

	require.Empty(t, failed)
	assert.Equal(t, "ads/door.wav", out["file"])
	assert.Equal(t, []sent{{
		call: "POST /v1/sound-generation", format: "wav_44100", key: apiKey,
		body: map[string]any{"text": "door", "duration_seconds": 2.0, "loop": true, "model_id": "eleven_text_to_sound_v3"},
	}}, f.calls)
}

func TestVoices_ListsThem(t *testing.T) {
	f := newFake(t)

	out, failed := f.run("voices", map[string]any{"language": "pt", "limit": 5})

	require.Empty(t, failed)
	assert.Equal(t, map[string]any{"voices": []map[string]any{{
		"id": "v1", "name": "Ana", "category": "premade", "description": "Calm",
		"labels": map[string]any{"accent": "brazilian"}, "previewUrl": "https://example.com/a.mp3",
	}}}, out)
	assert.Equal(t, "GET /v2/voices?include_total_count=false&language=pt&page_size=5", f.calls[0].call)
}

func TestFunctions_RefuseBeforeACall(t *testing.T) {
	tests := map[string]struct {
		function string
		input    map[string]any
		want     string
	}{
		"no key":          {"speech", map[string]any{"apiKey": " ", "text": "a", "voice": "v"}, "apiKey is required"},
		"no text":         {"speech", map[string]any{"voice": "v"}, "text is required"},
		"no voice":        {"speech", map[string]any{"text": "a"}, "voice is required"},
		"long text":       {"speech", map[string]any{"text": "ação", "voice": "v", "maxCharacters": 3}, "the text has 4 characters, more than maxCharacters (3): nothing was made"},
		"large limit":     {"speech", map[string]any{"text": "a", "voice": "v", "maxCharacters": 10001}, "maxCharacters must be from 1 to 10000"},
		"extension":       {"speech", map[string]any{"text": "a", "voice": "v", "output": "a.ogg"}, "output must end with .mp3 or .wav"},
		"music extension": {"music", map[string]any{"prompt": "a", "output": "a.wav"}, "output must end with .mp3"},
		"place":           {"music", map[string]any{"prompt": "a", "output": "../a.mp3"}, "output: "},
		"params":          {"music", map[string]any{"prompt": "a", "params": "x"}, "params must be of type"},
		"no music":        {"music", nil, "prompt is required, unless params has a composition_plan"},
		"long music":      {"music", map[string]any{"prompt": "a", "duration": 601}, "duration must be from 3 to 600 seconds"},
		"no effect":       {"soundEffect", nil, "prompt is required"},
		"long effect":     {"soundEffect", map[string]any{"prompt": "a", "duration": 31}, "duration must be from 0.5 to 30 seconds"},
		"too many voices": {"voices", map[string]any{"limit": 101}, "limit must be from 1 to 100"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)

			_, failed := f.run(tt.function, tt.input)

			assert.Contains(t, failed, tt.want)
			assert.Empty(t, f.calls)
		})
	}
}

func TestFunctions_FailedAnswers(t *testing.T) {
	busy := answer{http.StatusTooManyRequests, `{"detail":{"code":"concurrent_limit_exceeded","message":"Too many"}}`}
	tests := map[string]struct {
		first []answer
		calls int
		want  string
	}{
		"busy, then works": {[]answer{busy, {http.StatusServiceUnavailable, ""}}, 3, ""},
		"always busy":      {[]answer{busy, busy, busy, busy, busy, busy, busy}, 6, "elevenlabs answered 429: Too many (concurrent_limit_exceeded)"},
		"limit of the day": {[]answer{{http.StatusTooManyRequests, `{"detail":{"code":"daily_generation_limit_reached","message":"Come back tomorrow"}}`}}, 1, "Come back tomorrow"},
		"no credits":       {[]answer{{http.StatusPaymentRequired, `{"detail":{"status":"insufficient_credits","message":"No credits"}}`}}, 1, "elevenlabs answered 402: No credits (insufficient_credits)"},
		"wrong field":      {[]answer{{http.StatusUnprocessableEntity, `{"detail":[{"loc":["body","seed"],"msg":"not a number"}]}`}}, 1, `[{"loc":["body","seed"],"msg":"not a number"}]`},
		"no reason":        {[]answer{{http.StatusUnauthorized, ""}}, 1, "elevenlabs answered 401: Unauthorized"},
		"another address":  {[]answer{{http.StatusTemporaryRedirect, ""}}, 1, "elevenlabs answered 307"},
		"empty":            {[]answer{{http.StatusOK, ""}}, 1, "elevenlabs answered without audio"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, tt.first...)

			_, failed := f.run("music", map[string]any{"prompt": "a"})

			assert.Len(t, f.calls, tt.calls)
			assert.NotContains(t, failed, apiKey)
			if tt.want == "" {
				assert.Empty(t, failed)
				return
			}
			assert.Contains(t, failed, tt.want)
			exists, err := f.store.Exists(t.Context(), "ads/sound.mp3")
			require.NoError(t, err)
			assert.False(t, exists)
		})
	}
}
