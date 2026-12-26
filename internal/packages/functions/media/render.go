package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultFPS         = 30
	defaultMusicVolume = 0.3
	// stillScale is how much larger than the video a moving image is kept, so it moves smoothly.
	stillScale = 2
	zoomBy     = 0.12
	videoFile  = "video.mp4"
	// videoColors turns any picture into the colors of HD video. Without it, FFmpeg uses the ones
	// of old television for images, and they look off.
	videoColors = "out_color_matrix=bt709:out_range=tv"
	// fullHD is the pixels of a frame above which x264 looks at fewer frames ahead. With its usual
	// number, a vertical 4K video does not fit in the memory limit.
	fullHD = 1920 * 1080
)

// shapes are the sizes of a video, as width and height for each pixel of the shorter side.
var shapes = map[string][2]float64{
	"9:16": {1, 16.0 / 9}, "16:9": {16.0 / 9, 1}, "1:1": {1, 1}, "4:5": {1, 1.25},
}

var shapeNames = []string{"9:16", "16:9", "1:1", "4:5"}

func renderMetadata() workflow.FunctionMetadata {
	return pdf.Metadata(append([]workflow.ParameterSchema{
		required("scenes", "[]any", "The pictures in order, up to 100. Each is a file key, or an object with file (a video or an image) and optional start (second of the clip), duration (seconds; default the voice, the rest of the clip, or 4 for an image), voice (key of a narration for this scene), caption (text shown while the scene speaks), volume of the clip (0 to 2, default 1), fit (crop, pad or blur) and motion of an image (none, zoom-in or zoom-out)"),
		required("output", "string", "Key to write the video to. It ends with .mp4"),
		pdf.Param("aspect", "string", "Shape: 9:16 (default), 16:9, 1:1 or 4:5", "9:16").OneOf(shapeNames...),
		pdf.Param("resolution", "int", "Pixels of the shorter side, 240 to 2160 (default 1080). Above 1440, the server needs MEDIA_MAX_MEMORY_MB of 2048", 1080),
		pdf.Param("fps", "int", "Frames per second, 10 to 60 (default 30)", defaultFPS),
		pdf.Param("fit", "string", "How pictures of another shape fill the frame: crop cuts the sides (default), pad shows background, blur shows a blurred copy", fitCrop).OneOf(fits...),
		pdf.Param("motion", "string", "How images move: none (default), zoom-in or zoom-out", motionNone).OneOf(motions...),
		pdf.Param("background", "string", "Color behind pictures, such as #ffffff (default #000000)", defaultBackground),
		pdf.Param("transition", "string", "Between scenes: "+strings.Join(transitionNames, ", ")+" (default none)", "none").OneOf(transitionNames...),
		pdf.Param("transitionDuration", "float64", "Seconds, 0.1 to 3 (default 0.5)", 0.5),
		pdf.Param("voice", "string", "Key of a narration for the whole video. The last scene stays until it ends", nil),
		pdf.Param("music", "string", "Key of the music. It repeats until the end", nil),
		pdf.Param("musicVolume", "float64", "0 to 2 (default 0.3)", defaultMusicVolume),
		pdf.Param("ducking", "bool", "Lower the music while a voice speaks (default true)", true),
		pdf.Param("loudness", "float64", "Loudness of the whole video in LUFS, -40 to -5 (default -14, as YouTube). 0 leaves it as it is", defaultLoudness),
		pdf.Param("captions", "any", "Key of an .srt or .vtt file, or a list of objects with start, end and text", nil),
		pdf.Param("captionStyle", "map", "Optional position (bottom, middle, top), size (percentage of the shorter side, default 6), color, outline, uppercase and font (the name of a font of Google Fonts, or the key of a .ttf or .otf file)", nil),
	}, logoParams...), []workflow.ParameterSchema{
		pdf.Param("file", "string", "Key the video was written to", nil),
		pdf.Param("duration", "float64", "Seconds", nil),
		pdf.Param("width", "int", "Width in pixels", nil),
		pdf.Param("height", "int", "Height in pixels", nil),
		pdf.Param("hasAudio", "bool", "Whether there is sound", nil),
		pdf.Param("size", "int", "Size in bytes", nil),
		pdf.Param("scenes", "[]any", "Scenes: start and duration of each in the video, in seconds", nil),
	})
}

// movie is everything one render needs.
type movie struct {
	*job
	timeline
	cues  []cue
	style captionStyle
	logo  *logo
	sound sound
}

func render(ctx context.Context, j *job, input *workflow.FunctionInput) (map[string]any, error) {
	key, _, err := outputInput(input, ".mp4")
	if err != nil {
		return nil, err
	}
	m := &movie{job: j}
	loudness, err := loudnessInput(input)
	if err != nil {
		return nil, err
	}
	if err := m.read(ctx, input); err != nil {
		return nil, err
	}
	if err := m.draw(ctx); err != nil {
		return nil, err
	}
	name, err := m.finish(ctx, loudness)
	if err != nil {
		return nil, err
	}
	out, err := j.save(ctx, name, key)
	if err != nil {
		return nil, err
	}
	scenes := make([]any, len(m.scenes))
	for i, s := range m.scenes {
		scenes[i] = map[string]any{"start": round(m.seconds(s.first)), "duration": round(m.seconds(s.frames))}
	}
	out["duration"], out["width"], out["height"] = round(m.seconds(m.frames())), m.width, m.height
	out["hasAudio"], out["scenes"] = !m.sound.silent(), scenes
	return out, nil
}

func loudnessInput(input *workflow.FunctionInput) (float64, error) {
	target, err := optional(input, "loudness", defaultLoudness, -40, 0)
	if err == nil && target != 0 {
		return inRange("loudness", target, -40, -5)
	}
	return target, err
}

// read checks the inputs, copies the files and decides when everything happens.
func (m *movie) read(ctx context.Context, input *workflow.FunctionInput) error {
	if err := m.readFormat(input); err != nil {
		return err
	}
	if err := m.readScenes(ctx, input); err != nil {
		return err
	}
	if err := m.place(); err != nil {
		return err
	}
	if err := m.readSound(ctx, input); err != nil {
		return err
	}
	if length := m.seconds(m.frames()); length > m.MaxDuration.Seconds() {
		return fmt.Errorf("the video would have %.0f seconds, and the limit is %.0f (MEDIA_MAX_DURATION)", length, m.MaxDuration.Seconds())
	}
	var err error
	if m.logo, err = m.logoInput(ctx, input); err != nil {
		return err
	}
	return m.readCaptions(ctx, input)
}

// frameFormat is the size and the speed of a video.
type frameFormat struct {
	aspect             string
	width, height, fps int
}

func frameInput(input *workflow.FunctionInput) (frameFormat, error) {
	var f frameFormat
	var err error
	if f.aspect, err = choice("aspect", input.GetStr("aspect"), shapeNames); err != nil {
		return f, err
	}
	side, err := optional(input, "resolution", 1080, 240, 2160)
	if err != nil {
		return f, err
	}
	fps, err := optional(input, "fps", defaultFPS, 10, 60)
	if err != nil {
		return f, err
	}
	f.width, f.height, f.fps = even(side*shapes[f.aspect][0]), even(side*shapes[f.aspect][1]), int(fps)
	return f, nil
}

func (m *movie) readFormat(input *workflow.FunctionInput) error {
	f, err := frameInput(input)
	if err != nil {
		return err
	}
	m.width, m.height, m.fps = f.width, f.height, f.fps
	if m.background, err = colorOf("background", input.GetStr("background"), defaultBackground); err != nil {
		return err
	}
	name, err := choice("transition", input.GetStr("transition"), transitionNames)
	if err != nil {
		return err
	}
	length, err := optional(input, "transitionDuration", 0.5, 0.1, 3)
	if err != nil {
		return err
	}
	if m.transition = transitions[name]; m.transition != "" {
		m.fade = m.toFrames(length)
	}
	return nil
}

type sceneInput struct {
	File     string   `json:"file"`
	Start    seconds  `json:"start"`
	Duration seconds  `json:"duration"`
	Fit      string   `json:"fit"`
	Motion   string   `json:"motion"`
	Volume   *seconds `json:"volume"`
	Voice    string   `json:"voice"`
	Caption  string   `json:"caption"`
}

func (m *movie) readScenes(ctx context.Context, input *workflow.FunctionInput) error {
	items := input.GetAnySliceOrDefault("scenes", nil)
	if len(items) == 0 {
		return errNoScenes
	}
	if len(items) > maxScenes {
		return errManyScenes
	}
	fit, err := choice("fit", input.GetStr("fit"), fits)
	if err != nil {
		return err
	}
	motion, err := choice("motion", input.GetStr("motion"), motions)
	if err != nil {
		return err
	}
	for i, item := range items {
		in := sceneInput{Fit: fit, Motion: motion}
		if key, ok := item.(string); ok {
			in.File = key
		} else if err := decode(item, &in); err != nil {
			return itemError("scenes", i, err)
		}
		s, err := m.readScene(ctx, in, i == len(items)-1)
		if err != nil {
			return itemError("scenes", i, err)
		}
		m.scenes = append(m.scenes, s)
	}
	return nil
}

func (m *movie) readScene(ctx context.Context, in sceneInput, last bool) (scene, error) {
	s := scene{start: float64(in.Start), volume: 1, caption: in.Caption}
	var err error
	if s.fit, err = choice("fit", in.Fit, fits); err != nil {
		return s, err
	}
	if s.motion, err = choice("motion", in.Motion, motions); err != nil {
		return s, err
	}
	if in.Volume != nil {
		if s.volume, err = inRange("volume", float64(*in.Volume), 0, 2); err != nil {
			return s, err
		}
	}
	if in.Start < 0 || in.Duration < 0 {
		return s, errEmptyScene
	}
	if s.src, err = m.fetch(ctx, in.File); err != nil {
		return s, err
	}
	if !s.src.hasPicture() {
		return s, errNoPicture
	}
	if in.Voice != "" {
		if s.voice, err = m.fetchSound(ctx, "voice", in.Voice); err != nil {
			return s, err
		}
	}
	return s, m.setLength(&s, float64(in.Duration), last)
}

// fetchSound copies a file that must have sound and a known length.
func (j *job) fetchSound(ctx context.Context, name, key string) (*source, error) {
	src, err := j.fetch(ctx, key)
	switch {
	case err != nil:
		return nil, fmt.Errorf("%s: %w", name, err)
	case !src.hasSound():
		return nil, fmt.Errorf("%s: %w", name, errNotAudio)
	case src.duration == 0:
		return nil, fmt.Errorf("%s: %w", name, errNoDuration)
	}
	return src, nil
}

func (m *movie) readSound(ctx context.Context, input *workflow.FunctionInput) error {
	if key := input.GetStr("voice"); key != "" {
		voice, err := m.fetchSound(ctx, "voice", key)
		if err != nil {
			return err
		}
		m.hold(m.toFrames(voice.duration))
		m.sound.voices = append(m.sound.voices, track{src: voice, length: voice.duration, volume: 1})
	}
	m.sound.length = m.seconds(m.frames())
	for i, s := range m.scenes {
		at := m.seconds(s.first)
		if s.voice != nil {
			m.sound.voices = append(m.sound.voices, track{src: s.voice, length: s.voice.duration, at: at, volume: 1})
		}
		if s.src.hasSound() && s.volume > 0 {
			m.sound.tracks = append(m.sound.tracks, track{
				src: s.src, start: s.start, length: m.seconds(s.frames), at: at, volume: s.volume,
				fadeIn: max(m.seconds(m.sharedBefore(i)), declick), out: max(m.seconds(m.sharedAfter(i)), declick),
			})
		}
	}
	key := input.GetStr("music")
	if key == "" {
		return nil
	}
	volume, err := optional(input, "musicVolume", defaultMusicVolume, 0, 2)
	if err != nil {
		return err
	}
	music, err := m.fetchSound(ctx, "music", key)
	if err != nil {
		return err
	}
	m.sound.ducking = input.Get("ducking") == nil || pdf.BoolInput(input, "ducking")
	m.sound.music = &track{src: music, length: m.sound.length, volume: volume, fadeIn: declick, out: min(musicFadeOut, m.sound.length/2)}
	return nil
}

func (m *movie) readCaptions(ctx context.Context, input *workflow.FunctionInput) error {
	var err error
	if m.style, err = captionStyleInput(input); err != nil {
		return err
	}
	if m.cues, err = m.captionsInput(ctx, input.Get("captions")); err != nil {
		return err
	}
	size := float64(min(m.width, m.height)) * float64(m.style.Size) / 100
	letters := max(int(float64(m.width)*0.8/(size*0.6)), 8)
	for i, s := range m.scenes {
		length := m.seconds(s.frames - m.sharedAfter(i))
		if s.voice != nil {
			length = min(length, s.voice.duration)
		}
		m.cues = append(m.cues, splitCaption(s.caption, m.seconds(s.first), length, letters)...)
	}
	if len(m.cues) == 0 {
		return nil
	}
	if err := m.useFont(ctx, &m.style); err != nil {
		return err
	}
	return m.writeCaptions(m.cues, m.style, m.width, m.height)
}

// draw encodes the video in pieces and joins them. No frame is encoded twice.
func (m *movie) draw(ctx context.Context) error {
	if err := m.drawStills(ctx); err != nil {
		return err
	}
	var list strings.Builder
	list.WriteString("ffconcat version 1.0\n")
	for i, p := range m.pieces() {
		name := fmt.Sprintf("piece%d.mp4", i)
		if err := m.drawPiece(ctx, p, name); err != nil {
			return fmt.Errorf("scenes[%d]: %w", p.scene, err)
		}
		fmt.Fprintf(&list, "file %s\nduration %s\n", name, sec(m.seconds(p.frames)))
	}
	if err := os.WriteFile(m.path("pieces.txt"), []byte(list.String()), 0o600); err != nil {
		return err
	}
	return m.runFFmpeg(ctx, "-f", "concat", "-i", "pieces.txt", "-c", "copy", "-movflags", "+faststart", videoFile)
}

// drawStills puts each image in the shape of the video once, whatever the number of pieces it is in.
func (m *movie) drawStills(ctx context.Context) error {
	done := map[string]string{}
	for i := range m.scenes {
		s := &m.scenes[i]
		if s.src.kind != kindImage {
			continue
		}
		shape := frameShape{width: m.width, height: m.height, fit: s.fit, background: m.background}
		if s.motion != motionNone {
			shape.width, shape.height = m.width*stillScale, m.height*stillScale
		}
		id := fmt.Sprintf("%s %dx%d %s", s.src.name, shape.width, shape.height, s.fit)
		if done[id] == "" {
			done[id] = fmt.Sprintf("still%d.png", i)
			args := stillGraph(s.src.name, shape).command("still", done[id], "-frames:v", "1", "-pix_fmt", "rgb24")
			if err := m.runFFmpeg(ctx, args...); err != nil {
				return itemError("scenes", i, err)
			}
		}
		s.still = done[id]
	}
	return nil
}

func (m *movie) drawPiece(ctx context.Context, p piece, name string) error {
	g := &graph{}
	out := "a"
	m.layer(g, p.scene, p.from, p.frames, out)
	if p.into {
		m.layer(g, p.scene+1, 0, p.frames, "b")
		g.filter("[a][b]xfade=transition=%s:duration=%s:offset=0,format=yuv420p[mixed]", m.transition, sec(m.seconds(p.frames)))
		out = "mixed"
	}
	if m.logo != nil {
		m.logo.draw(g, out, "marked", m.width, m.height, true)
		out = "marked"
	}
	if len(m.cues) > 0 {
		// The captions follow the clock of the whole video.
		at := sec(m.seconds(p.first))
		g.filter("[%s]setpts=PTS+%s/TB,ass=%s:fontsdir=%s,setpts=PTS-STARTPTS[captioned]", out, at, captionsFile, fontsDir)
		out = "captioned"
	}
	return m.runFFmpeg(ctx, g.command(out, name, m.encodeArgs(p.frames, m.fps, m.width, m.height)...)...)
}

// encodeArgs are the options of a video that phones, browsers and social networks play.
func (j *job) encodeArgs(frames, fps, width, height int) []string {
	args := []string{
		"-frames:v", strconv.Itoa(frames), "-r", strconv.Itoa(fps), "-an",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "20", "-profile:v", "high", "-pix_fmt", "yuv420p",
		"-g", strconv.Itoa(2 * fps), "-threads", strconv.Itoa(j.Threads),
		"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709", "-color_range", "tv",
	}
	if width*height > fullHD {
		args = append(args, "-x264-params", "sync-lookahead=0:rc-lookahead=5")
	}
	return args
}

// layer makes a stream with exactly these frames of a scene, in the shape of the video.
func (m *movie) layer(g *graph, index, from, frames int, out string) {
	s := m.scenes[index]
	exact := fmt.Sprintf("trim=end_frame=%d,settb=1/%[2]d,setpts=N,fps=%[2]d,setsar=1,setparams=range=tv:color_primaries=bt709:color_trc=bt709:colorspace=bt709[%s]", frames, m.fps, out)
	if s.still != "" {
		n := g.input(s.still)
		if s.motion == motionNone {
			g.filter("[%d:v]scale=%s,format=yuv420p,loop=loop=-1:size=1,%s", n, videoColors, exact)
			return
		}
		// 4:4:4 while it moves: with 4:2:0 the picture would jump two pixels at a time.
		g.filter("[%d:v]scale=%s,format=yuv444p,zoompan=z='%s':x='(iw-iw/zoom)/2':y='(ih-ih/zoom)/2':d=%d:s=%dx%d:fps=%d,format=yuv420p,%s",
			n, videoColors, zoom(s, from), frames, m.width, m.height, m.fps, exact)
		return
	}
	n := g.input(s.src.name, "-ss", sec(m.seek(s, from)), "-t", sec(m.seconds(frames)+1), "-an")
	g.filter("[%d:v]%sfps=%d:start_time=0,%s,format=yuv420p,tpad=stop_mode=clone:stop=-1,%s", n, s.src.colors(), m.fps, m.shape(g, s, out), exact)
}

// seek returns the second of the clip that a frame of the scene shows. A scene longer than its
// clip stays on the last picture.
func (m *movie) seek(s scene, from int) float64 {
	at := s.start + m.seconds(from)
	if s.src.duration == 0 {
		return at
	}
	margin := 0.1
	if s.src.fps > 0 {
		margin = max(margin, 2/s.src.fps)
	}
	return max(min(at, s.src.duration-margin), 0)
}

// shape returns the filters that fit a clip in the frame.
func (m *movie) shape(g *graph, s scene, name string) string {
	const colors = ":" + videoColors
	switch s.fit {
	case fitPad:
		return fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease:force_divisible_by=2%s,pad=%[1]d:%[2]d:(ow-iw)/2:(oh-ih)/2:color=0x%[4]s", m.width, m.height, colors, m.background)
	case fitBlur:
		far, near := "far"+name, "near"+name
		g.filter("[%s]%s,scale=%d:%d%s,format=yuv420p[%[1]sbg]", far, blurred(m.width, m.height), m.width, m.height, colors)
		g.filter("[%s]scale=%d:%d:force_original_aspect_ratio=decrease:force_divisible_by=2%s,format=yuv420p[%[1]sfg]", near, m.width, m.height, colors)
		return fmt.Sprintf("split[%s][%s];[%[1]sbg][%[2]sfg]overlay=(W-w)/2:(H-h)/2", far, near)
	default:
		// Cut first: a wide clip scaled to the height of a tall video needs three times the memory.
		return fmt.Sprintf("crop='min(iw,ih*%[1]d/%[2]d)':'min(ih,iw*%[2]d/%[1]d)',scale=%[1]d:%[2]d%[3]s", m.width, m.height, colors)
	}
}

// zoom is the size of a moving image at each frame, the same in every piece of the scene.
func zoom(s scene, from int) string {
	steps := max(s.frames-1, 1)
	if s.motion == motionOut {
		return fmt.Sprintf("%v-%v*(on+%d)/%d", 1+zoomBy, zoomBy, from, steps)
	}
	return fmt.Sprintf("1+%v*(on+%d)/%d", zoomBy, from, steps)
}

// finish adds the sound to the pictures and returns the name of the file.
func (m *movie) finish(ctx context.Context, loudness float64) (string, error) {
	if m.sound.silent() {
		return videoFile, nil
	}
	if err := m.mix(ctx, m.sound); err != nil {
		return "", errors.Join(errors.New("mix the sound"), err)
	}
	level, err := m.level(ctx, loudness)
	if err != nil {
		return "", err
	}
	const name = "final.mp4"
	return name, m.runFFmpeg(ctx, "-i", videoFile, "-i", mixFile, "-map", "0:v:0", "-map", "1:a:0", "-c:v", "copy",
		"-af", level, "-c:a", "aac", "-b:a", "192k", "-movflags", "+faststart", name)
}
