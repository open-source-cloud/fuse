package media

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// Ways an image moves while it is shown
const (
	motionNone = "none"
	motionIn   = "zoom-in"
	motionOut  = "zoom-out"
)

var motions = []string{motionNone, motionIn, motionOut}

// transitions are the names a workflow may use, and what ffmpeg calls them.
var transitions = map[string]string{
	"none": "", "fade": "fade", "dissolve": "dissolve", "fade-black": "fadeblack", "fade-white": "fadewhite",
	"slide-left": "slideleft", "slide-right": "slideright", "slide-up": "slideup", "slide-down": "slidedown",
	"wipe-left": "wipeleft", "wipe-right": "wiperight", "circle": "circleopen", "zoom": "zoomin",
}

var transitionNames = []string{
	"none", "fade", "dissolve", "fade-black", "fade-white", "slide-left", "slide-right", "slide-up", "slide-down",
	"wipe-left", "wipe-right", "circle", "zoom",
}

const (
	defaultImageSeconds = 4
	maxScenes           = 100
)

var (
	errNoScenes   = errors.New("scenes needs at least one scene")
	errManyScenes = fmt.Errorf("scenes has more than %d scenes: render in parts", maxScenes)
	errEmptyScene = errors.New("the scene has no length: check start and duration")
	errShortScene = errors.New("the scene is shorter than its transitions")
	errLongVoice  = errors.New("the voice is longer than the duration of the scene")
)

// scene is one picture on the timeline. Its lengths are in frames of the video being made.
type scene struct {
	src     *source
	start   float64 // second of the file it starts at
	fit     string
	motion  string
	volume  float64
	voice   *source
	caption string

	first, frames int
	still         string // the image, already in the shape of the video
}

// timeline is the video to make.
type timeline struct {
	width, height, fps int
	background         string
	transition         string // as ffmpeg calls it, empty for a cut
	fade               int    // frames two scenes share
	scenes             []scene
}

func (t *timeline) toFrames(seconds float64) int { return int(math.Round(seconds * float64(t.fps))) }

func (t *timeline) seconds(frames int) float64 { return float64(frames) / float64(t.fps) }

// frames is the length of the video.
func (t *timeline) frames() int {
	last := t.scenes[len(t.scenes)-1]
	return last.first + last.frames
}

// setLength decides how long a scene is shown: what the workflow asked for, or the length of its
// voice, or the rest of the clip.
func (t *timeline) setLength(s *scene, wanted float64, last bool) error {
	shared := t.fade
	if last {
		shared = 0
	}
	switch {
	case wanted > 0:
		s.frames = t.toFrames(wanted)
		if s.voice != nil && t.toFrames(s.voice.duration) > s.frames {
			return errLongVoice
		}
	case s.voice != nil:
		// The next voice starts with the next scene, so this one ends before the transition.
		s.frames = int(math.Ceil(s.voice.duration*float64(t.fps))) + shared
	case s.src.kind == kindImage:
		s.frames = t.toFrames(defaultImageSeconds)
	case s.src.duration == 0:
		return errNoDuration
	default:
		s.frames = t.toFrames(s.src.duration - s.start)
	}
	if s.frames <= 0 {
		return errEmptyScene
	}
	return nil
}

// place puts the scenes one after the other. A transition makes two scenes share some frames.
func (t *timeline) place() error {
	at := 0
	for i := range t.scenes {
		s := &t.scenes[i]
		s.first = at
		if s.frames < t.sharedBefore(i)+t.sharedAfter(i) {
			return itemError("scenes", i, errShortScene)
		}
		at += s.frames - t.sharedAfter(i)
	}
	return nil
}

func (t *timeline) sharedBefore(i int) int {
	if i == 0 {
		return 0
	}
	return t.fade
}

func (t *timeline) sharedAfter(i int) int {
	if i == len(t.scenes)-1 {
		return 0
	}
	return t.fade
}

// hold keeps the last scene on screen until the video has this many frames, so a narration is
// never cut.
func (t *timeline) hold(frames int) {
	if missing := frames - t.frames(); missing > 0 {
		t.scenes[len(t.scenes)-1].frames += missing
	}
}

// piece is a part of the video that is encoded by itself: frames of one scene, or the
// transition from a scene to the next one.
type piece struct {
	scene  int
	from   int // first frame, counted from the start of the scene
	frames int
	into   bool // the scene turns into the next one
	first  int  // frame of the video it starts at
}

// pieces cuts the video in parts that need one or two files each. One command with every scene
// would keep a decoder open for each of them, and its memory would grow with the video.
func (t *timeline) pieces() []piece {
	pieces := make([]piece, 0, 2*len(t.scenes))
	for i, s := range t.scenes {
		before, after := t.sharedBefore(i), t.sharedAfter(i)
		if n := s.frames - before - after; n > 0 {
			pieces = append(pieces, piece{scene: i, from: before, frames: n, first: s.first + before})
		}
		if after > 0 {
			from := s.frames - after
			pieces = append(pieces, piece{scene: i, from: from, frames: after, into: true, first: s.first + from})
		}
	}
	return slices.Clip(pieces)
}
