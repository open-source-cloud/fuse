package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	sampleRate      = 48000
	defaultLoudness = -14 // LUFS, what the large video sites play at
	peak            = -1.5
	musicFadeOut    = 2   // seconds
	declick         = .01 // seconds of fade that keep a cut from clicking
	mixFile         = "mix.wav"
	quietest        = -70 // LUFS under which there is nothing to make louder
)

// track is a sound on the timeline, in seconds.
type track struct {
	src         *source
	start       float64 // in the file
	length      float64
	at          float64 // on the timeline
	volume      float64
	fadeIn, out float64
}

// sound is everything that is heard.
type sound struct {
	tracks  []track // sound of the scenes
	voices  []track
	music   *track // repeats until the end
	ducking bool   // lower the music while a voice speaks
	length  float64
}

func (s *sound) silent() bool { return len(s.tracks) == 0 && len(s.voices) == 0 && s.music == nil }

func (g *graph) track(t track, out string, options ...string) {
	n := g.input(t.src.name, append(options, "-ss", sec(t.start), "-t", sec(t.length), "-vn")...)
	filters := []string{
		fmt.Sprintf("[%d:a]aresample=%d:async=1:first_pts=0,aformat=sample_fmts=fltp:channel_layouts=stereo,atrim=end=%s", n, sampleRate, sec(t.length)),
		"volume=" + sec(t.volume),
	}
	if t.fadeIn > 0 {
		filters = append(filters, "afade=t=in:d="+sec(t.fadeIn))
	}
	if t.out > 0 {
		filters = append(filters, fmt.Sprintf("afade=t=out:st=%s:d=%s", sec(max(t.length-t.out, 0)), sec(t.out)))
	}
	if t.at > 0 {
		filters = append(filters, fmt.Sprintf("adelay=%dS:all=1", int(t.at*sampleRate)))
	}
	g.filter("%s[%s]", strings.Join(filters, ","), out)
}

// group adds up tracks. It keeps their volumes.
func (g *graph) group(tracks []track, out string) {
	labels := ""
	for i, t := range tracks {
		label := fmt.Sprintf("%s%d", out, i)
		g.track(t, label)
		labels += "[" + label + "]"
	}
	g.filter("%samix=inputs=%d:normalize=0[%s]", labels, len(tracks), out)
}

// mix writes all sounds to one file with the length of the video.
func (j *job) mix(ctx context.Context, s sound) error {
	g := &graph{}
	var parts []string
	if len(s.tracks) > 0 {
		g.group(s.tracks, "scenes")
		parts = append(parts, "scenes")
	}
	if len(s.voices) > 0 {
		g.group(s.voices, "voices")
		parts = append(parts, "voices")
	}
	if s.music != nil {
		g.track(*s.music, "music", "-stream_loop", "-1")
		if s.ducking && len(s.voices) > 0 {
			g.filter("[voices]apad=whole_dur=%s,asplit[speech][key]", sec(s.length))
			g.filter("[music][key]sidechaincompress=threshold=0.02:ratio=8:attack=30:release=500[ducked]")
			parts[len(parts)-1] = "speech"
			parts = append(parts, "ducked")
		} else {
			parts = append(parts, "music")
		}
	}
	g.filter("[%s]amix=inputs=%d:normalize=0,apad=whole_dur=%[3]s,atrim=end=%[3]s[mix]", strings.Join(parts, "]["), len(parts), sec(s.length))
	return j.runFFmpeg(ctx, g.command("mix", mixFile, "-c:a", "pcm_f32le")...)
}

// loudness is what loudnorm measures. It writes numbers as text, and -inf for silence.
type loudness struct {
	Input     string `json:"input_i"`
	TruePeak  string `json:"input_tp"`
	Range     string `json:"input_lra"`
	Threshold string `json:"input_thresh"`
	Offset    string `json:"target_offset"`
}

// level returns the filters that bring the mix to a loudness. It measures the whole mix first,
// so that one volume fits all of it. A target of 0 leaves the mix as it is.
func (j *job) level(ctx context.Context, target float64) (string, error) {
	limiter := fmt.Sprintf("alimiter=limit=0.89:level=0,aresample=%d", sampleRate)
	if target == 0 {
		return limiter, nil
	}
	norm := fmt.Sprintf("loudnorm=I=%s:TP=%v:LRA=11", sec(target), peak)
	log, err := j.runWithLog(ctx, "info", "-i", mixFile, "-af", norm+":print_format=json", "-f", "null", "-")
	if err != nil {
		return "", err
	}
	open, end := strings.LastIndex(log, "{"), strings.LastIndex(log, "}")
	var m loudness
	if open < 0 || end < open {
		return "", errors.New("ffmpeg did not measure the loudness")
	}
	if err := json.Unmarshal([]byte(log[open:end+1]), &m); err != nil {
		return "", fmt.Errorf("read the loudness: %w", err)
	}
	var lufs seconds
	if err := json.Unmarshal([]byte(`"`+m.Input+`"`), &lufs); err != nil || lufs < quietest {
		return limiter, nil // silence
	}
	return fmt.Sprintf("%s:measured_I=%s:measured_TP=%s:measured_LRA=%s:measured_thresh=%s:offset=%s:linear=true,aresample=%d",
		norm, m.Input, m.TruePeak, m.Range, m.Threshold, m.Offset, sampleRate), nil
}
