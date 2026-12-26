package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	kindVideo = "video"
	kindAudio = "audio"
	kindImage = "image"

	maxImagePixels = 50_000_000
	maxVideoPixels = 4096 * 2304
)

var (
	// ErrBadFile is returned for a file FFmpeg does not read, or that is not allowed
	ErrBadFile = errors.New("the file is not a video, an audio or an image of a known format")
	// ErrTooManyPixels is returned for a picture that would need too much memory
	ErrTooManyPixels = errors.New("the picture is too large: videos go up to 4096x2304 and images up to 50 megapixels")
	errNotAudio      = errors.New("the file has no sound")
	errNoPicture     = errors.New("the file has no picture")
	errNoDuration    = errors.New("the file does not say how long it is: set duration")
)

// source is a file in the folder of a job.
type source struct {
	name                   string
	kind                   string
	format                 string
	duration               float64 // seconds, 0 when unknown
	width, height          int     // as shown, after the rotation a phone asks for
	fps                    float64
	unmarkedHD             bool // an HD video that does not name its colors
	videoCodec, audioCodec string
	sampleRate, channels   int
}

func (s *source) hasSound() bool { return s.audioCodec != "" }

func (s *source) hasPicture() bool { return s.videoCodec != "" }

type probeStream struct {
	Type        string `json:"codec_type"`
	Codec       string `json:"codec_name"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	FrameRate   string `json:"avg_frame_rate"`
	Colors      string `json:"color_space"`
	Duration    string `json:"duration"`
	SampleRate  string `json:"sample_rate"`
	Channels    int    `json:"channels"`
	Disposition struct {
		AttachedPic int `json:"attached_pic"`
	} `json:"disposition"`
	SideData []struct {
		Rotation float64 `json:"rotation"`
	} `json:"side_data_list"`
}

type probeResult struct {
	Streams []probeStream `json:"streams"`
	Format  struct {
		Name     string `json:"format_name"`
		Duration string `json:"duration"`
	} `json:"format"`
}

// probe reads what a file is.
func (j *job) probe(ctx context.Context, name string) (*source, error) {
	stdout, log := &cappedBuffer{limit: 1 << 20}, &cappedBuffer{limit: 4 << 10}
	args := append([]string{"-loglevel", "error"}, readArgs()...)
	args = append(args,
		"-show_entries", "format=format_name,duration:stream=codec_type,codec_name,width,height,avg_frame_rate,color_space,duration,sample_rate,channels:stream_disposition=attached_pic:stream_side_data=rotation",
		"-of", "json", name)
	if err := j.run(ctx, j.ffprobe, args, nil, stdout, log); err != nil {
		if errors.Is(err, ErrMemory) || ctx.Err() != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w (%w)", ErrBadFile, err)
	}
	var result probeResult
	if err := json.Unmarshal(stdout.buf.Bytes(), &result); err != nil {
		return nil, fmt.Errorf("read the answer of ffprobe: %w", err)
	}
	return result.source(name)
}

func (r probeResult) source(name string) (*source, error) {
	src := &source{name: name, kind: kindAudio, format: r.Format.Name, duration: number(r.Format.Duration)}
	for _, s := range r.Streams {
		switch {
		case s.Type == "video" && !src.hasPicture() && s.Disposition.AttachedPic == 0:
			src.setPicture(s)
		case s.Type == "audio" && !src.hasSound():
			src.audioCodec, src.channels = s.Codec, s.Channels
			src.sampleRate = int(number(s.SampleRate))
		}
	}
	if !src.hasPicture() && !src.hasSound() {
		return nil, ErrBadFile
	}
	limit := maxVideoPixels
	if src.kind == kindImage {
		limit = maxImagePixels
	}
	if src.width*src.height > limit {
		return nil, ErrTooManyPixels
	}
	return src, nil
}

func (s *source) setPicture(stream probeStream) {
	s.kind, s.videoCodec, s.fps = kindVideo, stream.Codec, ratio(stream.FrameRate)
	s.width, s.height = stream.Width, stream.Height
	if d := number(stream.Duration); d > 0 {
		s.duration = d // sound may go on after the last frame
	}
	s.unmarkedHD = min(stream.Width, stream.Height) >= 720 && (stream.Colors == "" || stream.Colors == "unknown")
	if strings.HasSuffix(s.format, "_pipe") {
		s.kind, s.duration, s.fps, s.unmarkedHD = kindImage, 0, 0, false
	}
	for _, side := range stream.SideData {
		if int(math.Abs(side.Rotation))%180 == 90 {
			s.width, s.height = s.height, s.width
		}
	}
}

// colors goes before the filters of a clip. Players show an HD video without a mark in the colors
// of HD, and FFmpeg in the ones of old television, so the mark is added.
func (s *source) colors() string {
	if s.unmarkedHD {
		return "setparams=colorspace=bt709,"
	}
	return ""
}

// number reads a number of ffprobe, which writes N/A for what it does not know.
func number(s string) float64 {
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return 0
	}
	return n
}

func ratio(s string) float64 {
	a, b, _ := strings.Cut(s, "/")
	if d := number(b); d > 0 {
		return number(a) / d
	}
	return number(a)
}

func infoMetadata() workflow.FunctionMetadata {
	return pdf.Metadata([]workflow.ParameterSchema{
		required("file", "string", "Object store key of a video, an audio or an image, relative to files/"),
	}, []workflow.ParameterSchema{
		pdf.Param("kind", "string", "video, audio or image", nil),
		pdf.Param("duration", "float64", "Seconds, 0 for an image", nil),
		pdf.Param("width", "int", "Width of the picture in pixels", nil),
		pdf.Param("height", "int", "Height of the picture in pixels", nil),
		pdf.Param("fps", "float64", "Frames per second", nil),
		pdf.Param("hasAudio", "bool", "Whether there is sound", nil),
		pdf.Param("videoCodec", "string", "Such as h264, hevc or png", nil),
		pdf.Param("audioCodec", "string", "Such as aac or mp3", nil),
		pdf.Param("sampleRate", "int", "Of the sound, in Hz", nil),
		pdf.Param("channels", "int", "Of the sound: 1 mono, 2 stereo", nil),
	})
}

func info(ctx context.Context, j *job, input *workflow.FunctionInput) (map[string]any, error) {
	src, err := j.fetch(ctx, input.GetStr("file"))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"kind": src.kind, "duration": round(src.duration), "width": src.width, "height": src.height,
		"fps": round(src.fps), "hasAudio": src.hasSound(), "videoCodec": src.videoCodec,
		"audioCodec": src.audioCodec, "sampleRate": src.sampleRate, "channels": src.channels,
	}, nil
}

// round keeps three decimals, which is a millisecond.
func round(n float64) float64 { return math.Round(n*1000) / 1000 }

func required(name, typ, description string) workflow.ParameterSchema {
	p := pdf.Param(name, typ, description, nil)
	p.Required = true
	return p
}
