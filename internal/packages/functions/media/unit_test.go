package media

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseCues_ReadsSRTAndWebVTT(t *testing.T) {
	want := []cue{{Start: 1.5, End: 3, Text: "Olá,\nmundo"}, {Start: 3600, End: 3602.25, Text: "fim"}}
	for name, text := range map[string]string{
		"srt":         "\ufeff1\r\n00:00:01,500 --> 00:00:03,000\r\nOlá,\r\nmundo\r\n\r\n2\r\n01:00:00,000 --> 01:00:02,250\r\nfim\r\n",
		"vtt":         "WEBVTT\n\nNOTE made by hand\n\n00:01.500 --> 00:03.000 align:start\nOlá,\nmundo\n\nid-2\n01:00:00.000 --> 01:00:02.250\nfim",
		"empty texts": "1\n00:00:00,000 --> 00:00:01,000\n\n\n2\n00:00:01,500 --> 00:00:03,000\nOlá,\nmundo\n\n3\n01:00:00,000 --> 01:00:02,250\nfim\n",
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, want, parseCues(text))
		})
	}
}

func TestSplitCaption_SharesTheTimeByLength(t *testing.T) {
	cues := splitCaption("Oi. A voz decide quanto tempo ela fica na tela.", 10, 9, 24)

	require.Len(t, cues, 3)
	assert.Equal(t, []string{"Oi.", "A voz decide quanto", "tempo ela fica na tela."}, []string{cues[0].Text, cues[1].Text, cues[2].Text})
	assert.InDelta(t, 10, float64(cues[0].Start), 0.001)
	assert.Equal(t, cues[0].End, cues[1].Start)
	assert.InDelta(t, 19, float64(cues[2].End), 0.001)
	assert.Greater(t, cues[2].End-cues[2].Start, cues[0].End-cues[0].Start)
	assert.Empty(t, splitCaption("  ", 0, 5, 20))
	assert.Len(t, splitCaption("umapalavramuitolongaparacaber aqui", 0, 5, 10), 2)
}

func TestASSText_KeepsWordsAndDropsCommands(t *testing.T) {
	for text, want := range map[string]string{
		"<i>a</i> <font color=\"#fff\">b</font>": "a b",
		`{\an8}top`:                              "top",
		"one\ntwo":                               `one\Ntwo`,
		"{x} 1 < 2":                              `\{x\} 1 < 2`,
		`a\Nb`:                                   "a\\\u2060Nb",
	} {
		assert.Equal(t, want, assText(text, false))
	}
	assert.Equal(t, "ÇÃO", assText("ção", true))
}

func TestTimeline_PiecesCoverEveryFrameOnce(t *testing.T) {
	image := &source{kind: kindImage}
	for _, fade := range []int{0, 5} {
		line := timeline{fps: 10, fade: fade, scenes: []scene{{src: image, frames: 20}, {src: image, frames: 10}, {src: image, frames: 30}}}
		require.NoError(t, line.place())

		next := 0
		for _, p := range line.pieces() {
			assert.Equal(t, next, p.first)
			assert.Equal(t, line.scenes[p.scene].first+p.from, p.first)
			next += p.frames
		}
		assert.Equal(t, 60-2*fade, next)
		assert.Equal(t, next, line.frames())
	}
}

// The programs read files that people send, so nothing secret may be in their environment.
func TestRun_GivesNoSecretsToThePrograms(t *testing.T) {
	// Arrange
	t.Setenv("DB_MYSQL_DSN", "secret")
	script := t.TempDir() + "/ffmpeg"
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\nenv >&2\npwd >&2\nexit 1\n"), 0o700)) //nolint:gosec // G306: it has to run
	pkg := &mediaPkg{Options: Options{FFmpegPath: script, FFprobePath: script, MaxMemoryMB: 100, MaxDiskMB: 1, Timeout: time.Minute}}
	j, err := pkg.newJob()
	require.NoError(t, err)

	// Act
	log, err := j.runWithLog(t.Context(), "error")

	// Assert
	require.Error(t, err)
	assert.Contains(t, log, j.dir)
	assert.NotContains(t, log, "secret")
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		name, _, _ := strings.Cut(line, "=")
		assert.Contains(t, []string{"PATH", "LD_LIBRARY_PATH", "LC_ALL", "HOME", "PWD", "OLDPWD", "SHLVL", "_", "FONTCONFIG_PATH", "FONTCONFIG_FILE", j.dir}, name)
	}
	require.NoError(t, j.close())
	assert.NoDirExists(t, j.dir)
}

func TestCappedBuffer_DropsWhatIsOverTheLimit(t *testing.T) {
	script := t.TempDir() + "/ffmpeg"
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\nhead -c 300000 /dev/zero | tr '\\0' a >&2\n"), 0o700)) //nolint:gosec // G306: it has to run
	j := &job{mediaPkg: &mediaPkg{Options: Options{MaxMemoryMB: 100}}, ffmpeg: script, dir: t.TempDir(), left: 1 << 20}

	log, err := j.runWithLog(t.Context(), "error")

	require.NoError(t, err)
	assert.Len(t, log, 64<<10)
}
