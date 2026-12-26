package media_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/media"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// samples are small files made with ffmpeg itself, by name and arguments.
var samples = map[string][]string{
	// Two seconds of red, landscape, with a tone.
	"red.mp4": {"-f", "lavfi", "-i", "color=c=red:s=320x180:r=25:d=2", "-f", "lavfi", "-i", "sine=f=440:d=2", "-pix_fmt", "yuv420p"},
	// Two seconds of blue without sound.
	"blue.mp4": {"-f", "lavfi", "-i", "color=c=blue:s=320x180:r=30:d=2", "-pix_fmt", "yuv420p"},
	// A white bar that moves from left to right.
	"bar.mp4":   {"-f", "lavfi", "-i", "color=c=black:s=320x180:r=30:d=4[b];color=c=white:s=20x180:r=30:d=4[w];[b][w]overlay=x=t*75", "-pix_fmt", "yuv420p"},
	"voice.mp3": {"-f", "lavfi", "-i", "sine=f=300:d=3"},
	"music.wav": {"-f", "lavfi", "-i", "sine=f=900:d=1"},
	"quiet.wav": {"-f", "lavfi", "-i", "sine=f=500:d=3,volume=0.05"},
	// An HD clip in the colors of HD, which does not say so.
	"hd.mp4":    {"-f", "lavfi", "-i", "color=c=0x00c800:s=1280x720:r=30:d=1,format=gbrp,scale=out_color_matrix=bt709:out_range=tv,format=yuv420p,setparams=colorspace=unknown"},
	"live.webm": {"-f", "lavfi", "-i", "color=c=green:s=64x64:r=10:d=1", "-c:v", "libvpx", "-live", "1"},
}

func requireFFmpeg(t *testing.T) {
	t.Helper()
	for _, program := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("%s is not installed", program)
		}
	}
}

func newStore(t *testing.T, names ...string) *files.Store {
	t.Helper()
	store := files.New(objectstore.NewMemoryObjectStore())
	for _, name := range names {
		path := filepath.Join(t.TempDir(), name)
		out, err := exec.Command("ffmpeg", append(append([]string{"-v", "error"}, samples[name]...), path)...).CombinedOutput()
		require.NoError(t, err, "%s: %s", name, out)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		put(t, store, name, data)
	}
	return store
}

func put(t *testing.T, store *files.Store, key string, data []byte) {
	t.Helper()
	_, err := store.Put(t.Context(), key, data)
	require.NoError(t, err)
}

// halves is a PNG with a green left half and a transparent right half.
func halves(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width / 2 {
			img.Set(x, y, color.NRGBA{G: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func start(ctx context.Context, t *testing.T, pkg *workflow.Package, fn string, data map[string]any) <-chan workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	done := make(chan workflow.FunctionOutput, 1)
	for _, f := range pkg.Functions {
		if f.ID != fn {
			continue
		}
		info := workflow.NewExecutionInfo("wf", "e", "", input).WithContext(ctx)
		info.Finish = func(out workflow.FunctionOutput) { done <- out }
		result, err := f.Function(info)
		require.NoError(t, err)
		require.True(t, result.Async)
		return done
	}
	t.Fatalf("function %s not found", fn)
	return nil
}

func run(t *testing.T, opts media.Options, fn string, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	select {
	case out := <-start(t.Context(), t, media.New(opts), fn, data):
		return out
	case <-time.After(2 * time.Minute):
		t.Fatal("the function did not finish")
		return workflow.FunctionOutput{}
	}
}

func succeed(t *testing.T, store *files.Store, fn string, data map[string]any) map[string]any {
	t.Helper()
	out := run(t, media.Options{Files: store}, fn, data)
	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	return out.Data
}

func fail(t *testing.T, opts media.Options, fn string, data map[string]any) string {
	t.Helper()
	out := run(t, opts, fn, data)
	require.Equal(t, workflow.FunctionError, out.Status, "%v", out.Data)
	return out.Data["error"].(string)
}

// local copies a file of the store to disk, for ffmpeg to look at.
func local(t *testing.T, store *files.Store, key string) string {
	t.Helper()
	data, err := store.Get(t.Context(), key)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), filepath.Base(key))
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

// pixel returns the color of a point of a frame. x and y go from 0 to 1.
func pixel(t *testing.T, path string, frame int, x, y float64) color.RGBA {
	t.Helper()
	matrix := "auto"
	if strings.HasSuffix(path, ".mp4") {
		matrix = "bt709"
	}
	filter := fmt.Sprintf("select=eq(n\\,%d),scale=in_color_matrix=%s,format=rgb24,crop=1:1:%f*iw:%f*ih", frame, matrix, x, y)
	out, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-vf", filter, "-frames:v", "1", "-f", "rawvideo", "-").Output()
	require.NoError(t, err)
	require.Len(t, out, 3, "frame %d", frame)
	return color.RGBA{R: out[0], G: out[1], B: out[2], A: 255}
}

func assertColor(t *testing.T, want, got color.RGBA) {
	t.Helper()
	for _, c := range [][2]uint8{{want.R, got.R}, {want.G, got.G}, {want.B, got.B}} {
		assert.InDelta(t, c[0], c[1], 12, "want %v, got %v", want, got)
	}
}

var (
	red   = color.RGBA{R: 253, A: 255}
	blue  = color.RGBA{B: 253, A: 255}
	green = color.RGBA{G: 200, A: 255}
	white = color.RGBA{R: 255, G: 255, B: 255, A: 255}
	black = color.RGBA{A: 255}
)

// times returns when each frame of a video is shown.
func times(t *testing.T, path string) []float64 {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v", "-show_entries", "frame=pts_time", "-of", "csv=p=0", path).Output()
	require.NoError(t, err)
	lines := strings.Fields(string(out))
	all := make([]float64, 0, len(lines))
	for _, line := range lines {
		n, err := strconv.ParseFloat(strings.Trim(line, ","), 64)
		require.NoError(t, err)
		all = append(all, n)
	}
	return all
}

// volume returns the average volume of one tone, in dB, between two seconds.
func volume(t *testing.T, path string, tone int, from, to float64) float64 {
	t.Helper()
	filter := fmt.Sprintf("atrim=%f:%f,bandpass=f=%d:width_type=h:w=40,volumedetect", from, to, tone)
	out, err := exec.Command("ffmpeg", "-hide_banner", "-i", path, "-af", filter, "-vn", "-f", "null", "-").CombinedOutput()
	require.NoError(t, err, "%s", out)
	_, rest, ok := strings.Cut(string(out), "mean_volume: ")
	require.True(t, ok, "%s", out)
	n, err := strconv.ParseFloat(strings.Fields(rest)[0], 64)
	require.NoError(t, err)
	return n
}

// lufs returns the loudness of a file.
func lufs(t *testing.T, path string) float64 {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-hide_banner", "-i", path, "-vn", "-af", "loudnorm=print_format=json", "-f", "null", "-").CombinedOutput()
	require.NoError(t, err, "%s", out)
	var m map[string]string
	require.NoError(t, json.Unmarshal(out[bytes.LastIndexByte(out, '{'):bytes.LastIndexByte(out, '}')+1], &m))
	n, err := strconv.ParseFloat(m["input_i"], 64)
	require.NoError(t, err)
	return n
}

func TestInfo_ReadsVideoAudioAndImage(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "red.mp4", "voice.mp3", "live.webm")
	put(t, store, "logo.png", halves(t, 40, 20))
	tests := []struct {
		file string
		want map[string]any
	}{
		{"red.mp4", map[string]any{"kind": "video", "width": 320, "height": 180, "fps": 25.0, "duration": 2.0, "hasAudio": true, "videoCodec": "h264", "audioCodec": "aac"}},
		{"voice.mp3", map[string]any{"kind": "audio", "width": 0, "hasAudio": true, "audioCodec": "mp3", "channels": 1}},
		{"logo.png", map[string]any{"kind": "image", "width": 40, "height": 20, "duration": 0.0, "hasAudio": false}},
		{"live.webm", map[string]any{"kind": "video", "duration": 0.0, "hasAudio": false}},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			// Act
			out := succeed(t, store, media.InfoFunctionID, map[string]any{"file": tt.file})

			// Assert
			for key, want := range tt.want {
				assert.Equal(t, want, out[key], key)
			}
		})
	}
}

func TestRender_JoinsScenesAtTheExactFrame(t *testing.T) {
	requireFFmpeg(t)
	// Arrange
	store := newStore(t, "red.mp4", "blue.mp4")
	put(t, store, "half.png", halves(t, 90, 160))

	// Act
	out := succeed(t, store, media.RenderFunctionID, map[string]any{
		"scenes":     []any{"red.mp4", map[string]any{"file": "blue.mp4", "start": "0.5", "duration": 1}, map[string]any{"file": "half.png", "duration": 1.5}},
		"resolution": 360, "background": "#ffffff", "output": "out/video.mp4",
	})

	// Assert
	assert.Equal(t, "out/video.mp4", out["file"])
	assert.Equal(t, 360, out["width"])
	assert.Equal(t, 640, out["height"])
	assert.InDelta(t, 4.5, out["duration"], 0.001)
	assert.Equal(t, true, out["hasAudio"])
	assert.Equal(t, []any{
		map[string]any{"start": 0.0, "duration": 2.0},
		map[string]any{"start": 2.0, "duration": 1.0},
		map[string]any{"start": 3.0, "duration": 1.5},
	}, out["scenes"])
	path := local(t, store, "out/video.mp4")
	shown := times(t, path)
	require.Len(t, shown, 135)
	for i, at := range shown {
		require.InDelta(t, float64(i)/30, at, 0.001, "frame %d", i)
	}
	assertColor(t, red, pixel(t, path, 59, 0.5, 0.5))
	assertColor(t, blue, pixel(t, path, 60, 0.5, 0.5))
	assertColor(t, blue, pixel(t, path, 89, 0.5, 0.5))
	assertColor(t, green, pixel(t, path, 90, 0.2, 0.5))
	assertColor(t, white, pixel(t, path, 134, 0.8, 0.5))
	assert.Greater(t, volume(t, path, 440, 0.2, 1.8), -40.0)
	assert.Less(t, volume(t, path, 440, 2.3, 4), -60.0)
}

func TestRender_TransitionSharesFramesOfTwoScenes(t *testing.T) {
	requireFFmpeg(t)
	// Arrange
	store := newStore(t, "red.mp4", "blue.mp4")

	// Act
	out := succeed(t, store, media.RenderFunctionID, map[string]any{
		"scenes": []any{"red.mp4", "blue.mp4"}, "resolution": 240, "transition": "fade", "transitionDuration": 0.5, "output": "v.mp4",
	})

	// Assert
	assert.InDelta(t, 3.5, out["duration"], 0.001)
	path := local(t, store, "v.mp4")
	require.Len(t, times(t, path), 105)
	assertColor(t, red, pixel(t, path, 44, 0.5, 0.5))
	assertColor(t, blue, pixel(t, path, 60, 0.5, 0.5))
	middle := pixel(t, path, 52, 0.5, 0.5)
	assert.InDelta(t, 128, middle.R, 30, "%v", middle)
	assert.InDelta(t, 128, middle.B, 30, "%v", middle)
}

func TestRender_ClipGoesOnAfterATransition(t *testing.T) {
	requireFFmpeg(t)
	// Arrange: the bar shows which moment of the clip is on screen.
	store := newStore(t, "red.mp4", "bar.mp4")

	// Act
	succeed(t, store, media.RenderFunctionID, map[string]any{
		"scenes": []any{map[string]any{"file": "red.mp4", "duration": 1}, "bar.mp4", map[string]any{"file": "red.mp4", "duration": 1}},
		"aspect": "16:9", "resolution": 240, "transition": "fade", "output": "v.mp4",
	})

	// Assert: scene 2 starts at frame 15, so frame 75 is its second 2, and frame 120 its second 3.5.
	path := local(t, store, "v.mp4")
	for frame, second := range map[int]float64{45: 1, 75: 2, 105: 3} {
		x := (second*75 + 10) / 320
		assertColor(t, white, pixel(t, path, frame, x, 0.5))
		assertColor(t, black, pixel(t, path, frame, x-0.08, 0.5))
		assertColor(t, black, pixel(t, path, frame, x+0.08, 0.5))
	}
}

func TestRender_Fit(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "red.mp4")
	put(t, store, "wide.png", halves(t, 320, 180))
	for _, tt := range []struct {
		fit  string
		want func(t *testing.T, top color.RGBA)
	}{
		{"crop", func(t *testing.T, top color.RGBA) { assertColor(t, red, top) }},
		{"pad", func(t *testing.T, top color.RGBA) { assertColor(t, color.RGBA{R: 0x20, G: 0x40, B: 0x60}, top) }},
		{"blur", func(t *testing.T, top color.RGBA) {
			assert.InDelta(t, 178, top.R, 30, "%v", top)
			assert.Less(t, top.B, uint8(40))
		}},
	} {
		t.Run(tt.fit, func(t *testing.T) {
			// Act
			succeed(t, store, media.RenderFunctionID, map[string]any{
				"scenes": []any{map[string]any{"file": "red.mp4", "duration": 0.5}, map[string]any{"file": "wide.png", "duration": 0.5}},
				"fit":    tt.fit, "background": "#204060", "resolution": 240, "output": "v.mp4",
			})

			// Assert
			path := local(t, store, "v.mp4")
			tt.want(t, pixel(t, path, 5, 0.5, 0.05))
			assertColor(t, red, pixel(t, path, 5, 0.5, 0.5))
			assertColor(t, green, pixel(t, path, 20, 0.2, 0.5))
		})
	}
}

func TestRender_ImageMovesTheSameAcrossPieces(t *testing.T) {
	requireFFmpeg(t)
	// Arrange: a black image with a white frame, which leaves the picture as it zooms in.
	img := image.NewGray(image.Rect(0, 0, 320, 320))
	for i := range 320 {
		for _, d := range []int{16, 17, 18, 19} {
			img.SetGray(d, i, color.Gray{Y: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	store := newStore(t, "red.mp4")
	put(t, store, "line.png", buf.Bytes())

	// Act
	succeed(t, store, media.RenderFunctionID, map[string]any{
		"scenes": []any{map[string]any{"file": "line.png", "duration": 2, "motion": "zoom-in"}, map[string]any{"file": "red.mp4", "duration": 1}},
		"aspect": "1:1", "resolution": 320, "transition": "wipe-left", "output": "v.mp4",
	})

	// Assert: the line starts at x=18 and has left the picture near the end.
	path := local(t, store, "v.mp4")
	assertColor(t, white, pixel(t, path, 0, 18.0/320, 0.5))
	assertColor(t, black, pixel(t, path, 44, 18.0/320, 0.5))
	line := func(frame int) float64 {
		zoom := 1 + 0.12*float64(frame)/59
		return 160 - (160-18)*zoom
	}
	for _, frame := range []int{20, 44, 46, 48} {
		got := pixel(t, path, frame, line(frame)/320, 0.5)
		assert.Greater(t, got.G, uint8(120), "frame %d at %f", frame, line(frame))
	}
}

func TestRender_VoiceMusicAndLoudness(t *testing.T) {
	requireFFmpeg(t)
	// Arrange: the voice has 3 seconds, and the music only 1.
	store := newStore(t, "blue.mp4", "voice.mp3", "music.wav")
	render := func(ducking bool) string {
		out := succeed(t, store, media.RenderFunctionID, map[string]any{
			"scenes": []any{map[string]any{"file": "blue.mp4", "voice": "voice.mp3"}, map[string]any{"file": "blue.mp4", "duration": 5}},
			"music":  "music.wav", "musicVolume": 1, "ducking": ducking, "resolution": 240, "output": "v.mp4",
		})
		assert.InDelta(t, 8.05, out["duration"], 0.1, "the first scene lasts as long as its voice")
		return local(t, store, "v.mp4")
	}

	// Act
	ducked, loud := render(true), render(false)

	// Assert
	assert.InDelta(t, -14, lufs(t, ducked), 1.5)
	assert.InDelta(t, -14, lufs(t, loud), 1.5)
	assert.Greater(t, volume(t, ducked, 300, 0.5, 2.5), -30.0)
	assert.Less(t, volume(t, ducked, 300, 3.8, 5.3), -40.0)
	during, after := volume(t, ducked, 900, 1, 2.5), volume(t, ducked, 900, 4.5, 5.8)
	assert.Greater(t, after-during, 6.0, "the music is lower while the voice speaks")
	during, after = volume(t, loud, 900, 1, 2.5), volume(t, loud, 900, 4.5, 5.8)
	assert.InDelta(t, during, after, 3)
}

func TestRender_LastSceneWaitsForTheNarration(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "bar.mp4", "voice.mp3")

	out := succeed(t, store, media.RenderFunctionID, map[string]any{
		"scenes": []any{map[string]any{"file": "bar.mp4", "start": 3}}, "voice": "voice.mp3", "aspect": "16:9", "resolution": 240, "output": "v.mp4",
	})

	assert.InDelta(t, 3.05, out["duration"], 0.06)
	path := local(t, store, "v.mp4")
	last := (4*75.0 + 7) / 320
	assertColor(t, white, pixel(t, path, 80, last, 0.5))
}

func TestRender_CaptionsAndLogo(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "blue.mp4")
	put(t, store, "logo.png", halves(t, 100, 100))
	put(t, store, "captions.srt", []byte("1\r\n00:00:00,500 --> 00:00:01,000\r\n<i>IIIIII</i>\r\n\r\n2\r\n00:00:02,500 --> 00:00:03,000\r\nMMMMMM\r\n"))
	for name, captions := range map[string]any{
		"file": "captions.srt",
		"list": []any{map[string]any{"start": 0.5, "end": 1, "text": "IIIIII"}, map[string]any{"start": 2.5, "end": 3, "text": "MMMMMM"}},
	} {
		t.Run(name, func(t *testing.T) {
			// Act
			succeed(t, store, media.RenderFunctionID, map[string]any{
				"scenes": []any{"blue.mp4", "blue.mp4"}, "captions": captions, "resolution": 240, "output": "v.mp4",
				"captionStyle": map[string]any{"position": "middle", "size": 20, "color": "#ffff00"},
				"logo":         "logo.png", "logoPosition": "top-left", "logoWidth": 20,
			})

			// Assert
			path := local(t, store, "v.mp4")
			for frame, want := range map[int]bool{10: false, 22: true, 40: false, 70: false, 82: true, 100: false} {
				assert.Equal(t, want, hasYellow(t, path, frame), "frame %d", frame)
			}
			assertColor(t, green, pixel(t, path, 90, 0.09, 0.06))
			assertColor(t, blue, pixel(t, path, 90, 0.2, 0.06))
		})
	}
}

// hasYellow says if letters are drawn in the middle of a frame.
func hasYellow(t *testing.T, path string, frame int) bool {
	t.Helper()
	filter := fmt.Sprintf("select=eq(n\\,%d),format=rgb24,crop=iw:ih/4", frame)
	out, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-vf", filter, "-frames:v", "1", "-f", "rawvideo", "-").Output()
	require.NoError(t, err)
	for i := 0; i+2 < len(out); i += 3 {
		if out[i] > 180 && out[i+1] > 180 && out[i+2] < 100 {
			return true
		}
	}
	return false
}

func TestRender_SceneCaptionFollowsTheVoice(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "blue.mp4", "voice.mp3")

	succeed(t, store, media.RenderFunctionID, map[string]any{
		"scenes":     []any{map[string]any{"file": "blue.mp4", "voice": "voice.mp3", "caption": "MMM.", "duration": 4}},
		"resolution": 240, "output": "v.mp4", "captionStyle": map[string]any{"position": "middle", "size": 20, "color": "#ffff00"},
	})

	path := local(t, store, "v.mp4")
	assert.True(t, hasYellow(t, path, 5))
	assert.True(t, hasYellow(t, path, 85))
	assert.False(t, hasYellow(t, path, 100))
}

func TestAudio_JoinsConvertsAndLevels(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "red.mp4", "quiet.wav")
	for _, ext := range []string{"mp3", "m4a", "wav", "flac", "ogg"} {
		t.Run(ext, func(t *testing.T) {
			// Act
			out := succeed(t, store, media.AudioFunctionID, map[string]any{
				"files": []any{"red.mp4", map[string]any{"file": "quiet.wav", "start": 1, "duration": 1}}, "loudness": -16, "output": "a." + ext,
			})

			// Assert
			assert.InDelta(t, 3, out["duration"], 0.05)
			path := local(t, store, "a."+ext)
			assert.InDelta(t, -16, lufs(t, path), 1.5)
			assert.Greater(t, volume(t, path, 440, 0.2, 1.8), -30.0)
			assert.Greater(t, volume(t, path, 500, 2.2, 2.8), volume(t, path, 440, 2.2, 2.8))
		})
	}
}

func TestAudio_ForSpeechRecognition(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "red.mp4")

	succeed(t, store, media.AudioFunctionID, map[string]any{"files": "red.mp4", "channels": 1, "sampleRate": 16000, "output": "a.wav"})

	out := succeed(t, store, media.InfoFunctionID, map[string]any{"file": "a.wav"})
	assert.Equal(t, 16000, out["sampleRate"])
	assert.Equal(t, 1, out["channels"])
}

func TestFrame_TakesTheMomentAskedFor(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "bar.mp4")
	for _, ext := range []string{"png", "jpg", "webp"} {
		t.Run(ext, func(t *testing.T) {
			out := succeed(t, store, media.FrameFunctionID, map[string]any{"file": "bar.mp4", "at": 2, "width": 160, "output": "f." + ext})

			assert.Equal(t, 160, out["width"])
			assert.Equal(t, 90, out["height"])
			assertColor(t, white, pixel(t, local(t, store, "f."+ext), 0, 160.0/320, 0.5))
		})
	}
	assert.Contains(t, fail(t, media.Options{Files: store}, media.FrameFunctionID, map[string]any{"file": "bar.mp4", "at": 9, "output": "f.png"}), "no frame")
}

// Every way through the package keeps the colors, whatever the file says about them.
func TestFunctions_KeepColors(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "hd.mp4")
	put(t, store, "green.png", halves(t, 200, 100))

	for _, fit := range []string{"crop", "blur", "pad"} {
		succeed(t, store, media.RenderFunctionID, map[string]any{
			"scenes": []any{map[string]any{"file": "hd.mp4", "duration": 0.5}, map[string]any{"file": "green.png", "duration": 0.5}, map[string]any{"file": "green.png", "duration": 0.5, "motion": "zoom-out"}},
			"fit":    fit, "resolution": 720, "logo": "green.png", "output": "v.mp4",
		})
		path := local(t, store, "v.mp4")
		for _, frame := range []int{5, 20, 35} {
			assertColor(t, green, pixel(t, path, frame, 0.1, 0.5))
			assertColor(t, green, pixel(t, path, frame, 0.84, 0.03))
		}
	}
	for _, ext := range []string{"png", "jpg", "webp"} {
		for _, file := range []string{"hd.mp4", "v.mp4"} {
			succeed(t, store, media.FrameFunctionID, map[string]any{"file": file, "output": "f." + ext})
			assertColor(t, green, pixel(t, local(t, store, "f."+ext), 0, 0.1, 0.5))
		}
	}
}

func TestImage_ResizesFitsAndMarks(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t)
	put(t, store, "in.png", halves(t, 400, 200))
	put(t, store, "logo.png", halves(t, 50, 50))
	tests := []struct {
		name          string
		input         map[string]any
		width, height int
		left, right   color.RGBA
	}{
		{"width only", map[string]any{"width": 100}, 100, 50, green, white},
		{"height only", map[string]any{"height": 100}, 200, 100, green, white},
		{"crop", map[string]any{"width": 100, "height": 100}, 100, 100, green, white},
		{"logo", map[string]any{"logo": "logo.png", "logoWidth": 40, "logoPosition": "bottom-right"}, 400, 200, green, white},
	}
	for _, tt := range tests {
		for _, ext := range []string{"png", "jpg", "webp"} {
			t.Run(tt.name+" "+ext, func(t *testing.T) {
				// Arrange
				input := map[string]any{"file": "in.png", "output": "out." + ext, "background": "#ffffff"}
				for k, v := range tt.input {
					input[k] = v
				}

				// Act
				out := succeed(t, store, media.ImageFunctionID, input)

				// Assert
				assert.Equal(t, tt.width, out["width"])
				assert.Equal(t, tt.height, out["height"])
				path := local(t, store, "out."+ext)
				assertColor(t, tt.left, pixel(t, path, 0, 0.1, 0.1))
				assertColor(t, tt.right, pixel(t, path, 0, 0.95, 0.1))
				if tt.name == "logo" {
					assertColor(t, green, pixel(t, path, 0, 0.7, 0.8))
				}
			})
		}
	}
}

func TestFunctions_RefuseBadInput(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "red.mp4", "blue.mp4", "voice.mp3", "live.webm")
	put(t, store, "logo.png", halves(t, 40, 20))
	put(t, store, "text.txt", []byte("hello"))
	one := func(scene any) map[string]any {
		return map[string]any{"scenes": []any{scene}, "output": "v.mp4", "resolution": 240}
	}
	with := func(key string, value any) map[string]any {
		data := one("red.mp4")
		data[key] = value
		return data
	}
	tests := []struct {
		name, fn string
		input    map[string]any
		want     string
	}{
		{"no scenes", media.RenderFunctionID, map[string]any{"output": "v.mp4"}, "at least one scene"},
		{"no output", media.RenderFunctionID, map[string]any{"scenes": []any{"red.mp4"}}, "output is required"},
		{"other format", media.RenderFunctionID, map[string]any{"scenes": []any{"red.mp4"}, "output": "v.avi"}, "must end with .mp4"},
		{"unknown field", media.RenderFunctionID, one(map[string]any{"file": "red.mp4", "lengthh": 3}), `scenes[0]: unknown field "lengthh"`},
		{"no file", media.RenderFunctionID, one(map[string]any{"duration": 3}), "scenes[0]: file is required"},
		{"missing file", media.RenderFunctionID, one("nope.mp4"), "file not found"},
		{"not a media file", media.RenderFunctionID, one("text.txt"), "not a video, an audio or an image"},
		{"sound as a scene", media.RenderFunctionID, one("voice.mp3"), "has no picture"},
		{"start after the end", media.RenderFunctionID, one(map[string]any{"file": "red.mp4", "start": 5}), "no length"},
		{"unknown length", media.RenderFunctionID, one("live.webm"), "set duration"},
		{"voice does not fit", media.RenderFunctionID, one(map[string]any{"file": "red.mp4", "voice": "voice.mp3", "duration": 1}), "voice is longer"},
		{"voice without sound", media.RenderFunctionID, with("voice", "blue.mp4"), "voice: the file has no sound"},
		{"bad color", media.RenderFunctionID, with("background", "red:s=9x9"), "must be a color"},
		{"bad fit", media.RenderFunctionID, with("fit", "stretch"), "fit must be one of crop, pad, blur"},
		{"bad transition", media.RenderFunctionID, with("transition", "fade:x"), "transition must be one of"},
		{"bad number", media.RenderFunctionID, with("fps", "many"), "fps must be a number"},
		{"loudness too high", media.RenderFunctionID, with("loudness", -2), "loudness must be from -40 to -5"},
		{"bad captions", media.RenderFunctionID, with("captions", []any{map[string]any{"start": 2, "end": 1, "text": "a"}}), "captions[0]: end must be after start"},
		{"captions without cues", media.RenderFunctionID, with("captions", "text.txt"), "no captions"},
		{"bad font", media.RenderFunctionID, mergeInput(with("captionStyle", map[string]any{"font": "text.txt"}), "captions", []any{map[string]any{"start": 0, "end": 1, "text": "a"}}), "must be a TrueType"},
		{"video as a logo", media.RenderFunctionID, with("logo", "red.mp4"), "logo must be an image"},
		{"short scene", media.RenderFunctionID, map[string]any{"scenes": []any{map[string]any{"file": "red.mp4", "duration": 0.2}, "red.mp4"}, "transition": "fade", "output": "v.mp4"}, "shorter than its transitions"},
		{"no files", media.AudioFunctionID, map[string]any{"output": "a.mp3"}, "at least one file"},
		{"no sound", media.AudioFunctionID, map[string]any{"files": []any{"blue.mp4"}, "output": "a.mp3"}, "files[0]: file: the file has no sound"},
		{"frame of a sound", media.FrameFunctionID, map[string]any{"file": "voice.mp3", "output": "a.png"}, "has no picture"},
		{"video as an image", media.ImageFunctionID, map[string]any{"file": "red.mp4", "output": "a.png"}, "use frame"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Contains(t, fail(t, media.Options{Files: store}, tt.fn, tt.input), tt.want)
		})
	}
}

func mergeInput(data map[string]any, key string, value any) map[string]any {
	data[key] = value
	return data
}

// A playlist names other files and addresses. Opening one would show files of the server in a
// video, or call addresses inside its network.
func TestInfo_RefusesFilesThatNameOtherFiles(t *testing.T) {
	requireFFmpeg(t)
	secret := filepath.Join(t.TempDir(), "secret.mp4")
	require.NoError(t, exec.Command("ffmpeg", append(append([]string{"-v", "error"}, samples["red.mp4"]...), secret)...).Run())
	for name, content := range map[string]string{
		"hls":    "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\nfile://" + secret + "\n#EXT-X-ENDLIST\n",
		"concat": "ffconcat version 1.0\nfile '" + secret + "'\n",
		"dash":   `<?xml version="1.0"?><MPD xmlns="urn:mpeg:dash:schema:mpd:2011"><Period><AdaptationSet><Representation id="1"><BaseURL>file://` + secret + `</BaseURL></Representation></AdaptationSet></Period></MPD>`,
		"svg":    `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><image xlink:href="file://` + secret + `"/></svg>`,
	} {
		t.Run(name, func(t *testing.T) {
			store := newStore(t)
			put(t, store, "in.mp4", []byte(content))

			assert.Contains(t, fail(t, media.Options{Files: store}, media.InfoFunctionID, map[string]any{"file": "in.mp4"}), media.ErrBadFile.Error())
		})
	}
}

func TestRender_StopsAtItsLimits(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "red.mp4", "blue.mp4")
	input := map[string]any{"scenes": []any{"red.mp4", "blue.mp4"}, "output": "v.mp4", "resolution": 1440}
	tests := []struct {
		name string
		opts media.Options
		want error
	}{
		{"time", media.Options{Timeout: 300 * time.Millisecond}, media.ErrTimeout},
		{"memory", media.Options{MaxMemoryMB: 60}, media.ErrMemory},
		{"length", media.Options{MaxDuration: 3 * time.Second}, errors.New("the video would have 4 seconds, and the limit is 3 (MEDIA_MAX_DURATION)")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			tt.opts.Files = store

			assert.Contains(t, fail(t, tt.opts, media.RenderFunctionID, input), tt.want.Error())

			left, err := os.ReadDir(tmp)
			require.NoError(t, err)
			assert.Empty(t, left, "the temporary files are deleted")
			exists, err := store.Exists(t.Context(), "v.mp4")
			require.NoError(t, err)
			assert.False(t, exists)
		})
	}
}

func TestRender_LargestSizeOfTheDefaultMemory(t *testing.T) {
	requireFFmpeg(t)
	store := newStore(t, "red.mp4", "blue.mp4")

	out := run(t, media.Options{Files: store}, media.RenderFunctionID, map[string]any{
		"scenes": []any{"red.mp4", "blue.mp4"}, "output": "v.mp4", "resolution": 1440, "fit": "blur", "transition": "fade",
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assert.Equal(t, 1440, out.Data["width"])
	assert.Equal(t, 2560, out.Data["height"])
}

func TestFunctions_WithoutFFmpeg(t *testing.T) {
	opts := media.Options{Files: files.New(objectstore.NewMemoryObjectStore()), FFmpegPath: "no-such-program"}

	assert.Equal(t, media.ErrNoFFmpeg.Error(), fail(t, opts, media.InfoFunctionID, map[string]any{"file": "a.mp4"}))
}

func TestFunctions_TakeTurns(t *testing.T) {
	requireFFmpeg(t)
	// Arrange
	store := newStore(t, "red.mp4")
	pkg := media.New(media.Options{Files: store, MaxConcurrent: 1})
	render := map[string]any{"scenes": []any{"red.mp4"}, "output": "v.mp4", "resolution": 1080}

	// Act: the second waits for the first, and the third is cancelled while it waits.
	first := start(t.Context(), t, pkg, media.RenderFunctionID, render)
	time.Sleep(100 * time.Millisecond)
	second := start(t.Context(), t, pkg, media.InfoFunctionID, map[string]any{"file": "red.mp4"})
	ctx, cancel := context.WithCancel(t.Context())
	third := start(ctx, t, pkg, media.InfoFunctionID, map[string]any{"file": "red.mp4"})
	cancel()

	// Assert
	assert.Equal(t, workflow.FunctionError, (<-third).Status)
	select {
	case <-first:
		t.Fatal("the first should still work")
	case <-second:
		t.Fatal("the second should wait")
	default:
	}
	assert.Equal(t, workflow.FunctionSuccess, (<-first).Status)
	assert.Equal(t, workflow.FunctionSuccess, (<-second).Status)
}
