package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const (
	browserStart = 30 * time.Second
	browserEnd   = 5 * time.Second
)

// ErrBrowserStart is returned when the browser of MEDIA_BROWSER_PATH does not start
var ErrBrowserStart = errors.New("the browser (MEDIA_BROWSER_PATH) did not start")

// listening is what Chromium writes when it can be reached.
var listening = regexp.MustCompile(`DevTools listening on (ws://\S+)`)

// startBrowser runs a Chromium on this machine for one video, and returns its address. Between
// videos there is none, so it uses no memory while FFmpeg works alone.
func (j *job) startBrowser(ctx context.Context) (address string, stop func(), err error) {
	program, err := exec.LookPath(j.BrowserPath)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", ErrBrowserStart, err)
	}
	home, err := os.MkdirTemp("", "fuse-browser-")
	if err != nil {
		return "", nil, err
	}
	args := []string{
		"--headless", "--disable-gpu", "--remote-debugging-port=0", "--user-data-dir=" + home,
		"--disable-dev-shm-usage", "--no-first-run", "--no-default-browser-check", "--disable-extensions",
		"--disable-background-networking", "--disable-component-update", "--disable-sync", "--mute-audio",
		"--disable-background-timer-throttling", "--disable-renderer-backgrounding", "--disable-backgrounding-occluded-windows",
	}
	if j.BrowserNoSandbox {
		args = append(args, "--no-sandbox")
	}
	ctx, kill := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, program, append(args, "about:blank")...) //nolint:gosec // G204: the program comes from the server config, and the arguments are fixed
	cmd.Dir, cmd.Env, cmd.WaitDelay = home, append(j.env(), "HOME="+home), browserEnd
	found := make(chan string, 1)
	log := &cappedBuffer{limit: 64 << 10, onWrite: func(written []byte) {
		if m := listening.FindSubmatch(written); m != nil {
			select {
			case found <- string(m[1]):
			default:
			}
		}
	}}
	cmd.Stdout, cmd.Stderr = io.Discard, log
	if err := cmd.Start(); err != nil {
		kill()
		return "", nil, errors.Join(fmt.Errorf("%w: %w", ErrBrowserStart, err), os.RemoveAll(home))
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = cmd.Wait() // a browser that was told to close, or killed, has nothing to say
	}()
	stop = func() {
		select {
		case <-ended:
		case <-time.After(browserEnd):
		}
		kill()
		<-ended
		_ = os.RemoveAll(home) // what is left goes with the temporary folder of the machine
	}
	select {
	case address := <-found:
		return address, stop, nil
	case <-ended:
		stop()
		return "", nil, fmt.Errorf("%w: %s", ErrBrowserStart, lastLines(log.String()))
	case <-time.After(browserStart):
		kill()
		stop()
		return "", nil, fmt.Errorf("%w in %s", ErrBrowserStart, browserStart)
	case <-ctx.Done():
		stop()
		return "", nil, context.Cause(ctx)
	}
}

// lastLines is the end of what a program wrote, where the reason of a failure is.
func lastLines(text string) string {
	text = strings.TrimSpace(text)
	if len(text) > maxErrorText {
		text = strings.ToValidUTF8(text[len(text)-maxErrorText:], "")
	}
	return text
}
