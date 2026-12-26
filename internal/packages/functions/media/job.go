package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// formats are the only file formats FFmpeg may open. Playlists and scripts such as HLS and concat
// are out: they name other files and addresses, which FFmpeg would read.
const formats = "mov,matroska,webm,avi,mpegts,gif,mp3,wav,flac,ogg,aac," + imageFormats

const imageFormats = "png_pipe,jpeg_pipe,webp_pipe"

const maxErrorText = 500

var (
	// ErrNoFFmpeg is returned when the programs are not installed
	ErrNoFFmpeg = errors.New("ffmpeg is not installed on this server: see docs/packages/media.md, or set MEDIA_FFMPEG_PATH and MEDIA_FFPROBE_PATH")
	// ErrDisk is returned when a node needs more temporary space than it may use
	ErrDisk = errors.New("the files need more temporary space than the limit (MEDIA_MAX_DISK_MB)")
	// ErrMemory is returned when FFmpeg needs more memory than it may use
	ErrMemory = errors.New("ffmpeg needs more memory than the limit (MEDIA_MAX_MEMORY_MB): use a smaller size or smaller files")
	// ErrMissingPart is returned when the installed FFmpeg was built without something a node needs
	ErrMissingPart = errors.New("the installed ffmpeg was built without a part this node needs")
	// ErrFileRequired is returned when a file key is missing
	ErrFileRequired = errors.New("file is required")
)

// job is the work of one node: a folder of its own, and the programs that run in it.
type job struct {
	*mediaPkg
	ffmpeg, ffprobe string
	dir             string
	left            int64 // bytes that may still be copied to dir
	sources         map[string]*source
}

func (m *mediaPkg) newJob() (*job, error) {
	ffmpeg, err := exec.LookPath(m.FFmpegPath)
	if err != nil {
		return nil, ErrNoFFmpeg
	}
	ffprobe, err := exec.LookPath(m.FFprobePath)
	if err != nil {
		return nil, ErrNoFFmpeg
	}
	dir, err := os.MkdirTemp("", "fuse-media-")
	if err != nil {
		return nil, fmt.Errorf("create a temporary folder: %w", err)
	}
	return &job{
		mediaPkg: m, ffmpeg: ffmpeg, ffprobe: ffprobe, dir: dir,
		left: int64(m.MaxDiskMB) << 20, sources: map[string]*source{},
	}, nil
}

func (j *job) close() error { return os.RemoveAll(j.dir) }

func (j *job) path(name string) string { return filepath.Join(j.dir, name) }

// fetch copies a file of the object store to the folder, under a name that says nothing about it,
// and reads what it is. A key used twice is copied once.
func (j *job) fetch(ctx context.Context, key string) (*source, error) {
	if strings.TrimSpace(key) == "" {
		return nil, ErrFileRequired
	}
	if src, ok := j.sources[key]; ok {
		return src, nil
	}
	name := "in" + strconv.Itoa(len(j.sources))
	if err := j.copyIn(ctx, key, name); err != nil {
		return nil, err
	}
	src, err := j.probe(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	j.sources[key] = src
	return src, nil
}

func (j *job) copyIn(ctx context.Context, key, name string) error {
	body, err := j.Files.Open(ctx, key)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	file, err := os.Create(j.path(name))
	if err != nil {
		return err
	}
	n, err := io.Copy(file, io.LimitReader(body, j.left+1))
	if err = errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("copy %s: %w", key, err)
	}
	if j.left -= n; j.left < 0 {
		return ErrDisk
	}
	return nil
}

// save writes a file of the folder to the object store and returns its key and size.
func (j *job) save(ctx context.Context, name, key string) (map[string]any, error) {
	file, err := os.Open(j.path(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}
	saved, err := j.Files.PutStream(ctx, key, file)
	if err != nil {
		return nil, err
	}
	return map[string]any{"file": saved, "size": int(stat.Size())}, nil
}

// readArgs come before each -i of a file that a workflow gave.
func readArgs() []string {
	return []string{"-protocol_whitelist", "file", "-format_whitelist", formats}
}

func (j *job) runFFmpeg(ctx context.Context, args ...string) error {
	_, err := j.runWithLog(ctx, "error", args...)
	return err
}

// runWithLog runs ffmpeg and returns what it wrote to its log.
func (j *job) runWithLog(ctx context.Context, level string, args ...string) (string, error) {
	log := &cappedBuffer{limit: 64 << 10}
	err := j.run(ctx, j.ffmpeg, ffmpegArgs(level, args), nil, io.Discard, log)
	return log.String(), err
}

// pipeFFmpeg runs ffmpeg with a stream as its standard input.
func (j *job) pipeFFmpeg(ctx context.Context, stdin io.Reader, args ...string) error {
	return j.run(ctx, j.ffmpeg, ffmpegArgs("error", args), stdin, io.Discard, &cappedBuffer{limit: 64 << 10})
}

func ffmpegArgs(level string, args []string) []string {
	return append([]string{"-nostdin", "-hide_banner", "-nostats", "-loglevel", level, "-y", "-filter_threads", "1", "-filter_complex_threads", "1"}, args...)
}

// run starts a program in the folder of the job, without a shell and without the environment of
// the engine, and with its memory and the size of its files limited.
func (j *job) run(ctx context.Context, program string, argv []string, stdin io.Reader, stdout io.Writer, log *cappedBuffer) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	log.onWrite = func(written []byte) {
		// FFmpeg may wait forever for a thread it could not start, so it is stopped here.
		if outOfMemory(written) {
			stop(ErrMemory)
		}
	}
	cmd := exec.CommandContext(ctx, program, argv...) //nolint:gosec // G204: the program comes from the server config, and the arguments are built from checked numbers, names of a fixed list and files of the job
	cmd.Dir, cmd.Env = j.dir, j.env()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, log
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", filepath.Base(program), err)
	}
	limitProcess(cmd.Process.Pid, int64(j.MaxMemoryMB)<<20, max(j.left, 1<<20))
	if err := cmd.Wait(); err != nil {
		if errors.Is(context.Cause(ctx), ErrMemory) {
			return ErrMemory
		}
		return explain(filepath.Base(program), err, log.String())
	}
	return nil
}

// env is the whole environment the programs get, so the engine's secrets are not in it.
func (j *job) env() []string {
	env := []string{"LC_ALL=C.UTF-8", "HOME=" + j.dir}
	for _, name := range []string{"PATH", "LD_LIBRARY_PATH", "FONTCONFIG_PATH", "FONTCONFIG_FILE"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// addresses are the pointers in FFmpeg's messages, which mean nothing to a reader.
var addresses = regexp.MustCompile(` @ 0x[0-9a-f]+`)

// explain turns the failure of a program into an error that says what to do.
func explain(program string, err error, log string) error {
	if fileTooLarge(err) {
		return ErrDisk
	}
	log = strings.TrimSpace(addresses.ReplaceAllString(log, ""))
	if len(log) > maxErrorText {
		log = strings.ToValidUTF8(log[:maxErrorText], "")
	}
	for _, sign := range []string{"No such filter", "Unknown encoder", "Unrecognized option"} {
		if strings.Contains(log, sign) {
			return fmt.Errorf("%w: %s", ErrMissingPart, log)
		}
	}
	return fmt.Errorf("%s: %w: %s", program, err, log)
}

// outOfMemory looks for the messages of a program that reached its memory limit.
func outOfMemory(log []byte) bool {
	for _, sign := range []string{"Cannot allocate memory", "Out of memory", "malloc of size", "pthread_create"} {
		if bytes.Contains(log, []byte(sign)) {
			return true
		}
	}
	return false
}

// cappedBuffer keeps the first bytes up to limit and drops the rest. The buffer is a field and not
// embedded: io.Copy would find its ReadFrom and go around the limit.
type cappedBuffer struct {
	buf     bytes.Buffer
	limit   int
	onWrite func(written []byte) // sees everything that was kept so far
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	_, _ = b.buf.Write(p[:min(len(p), max(b.limit-b.buf.Len(), 0))])
	if b.onWrite != nil {
		b.onWrite(b.buf.Bytes())
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string { return b.buf.String() }
