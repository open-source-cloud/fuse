package sftp

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"os"
	"path"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/pkg/sftp"
)

const (
	defaultTimeout   = 2 * time.Minute
	maxTimeout       = 15 * time.Minute
	defaultListLimit = 1000
	maxInline        = 1 << 20
	maxFile          = files.DefaultMaxSize
)

var (
	// ErrPathRequired is returned when the path input is empty
	ErrPathRequired = errors.New("path is required")
	// ErrToRequired is returned when the to input of move is empty
	ErrToRequired = errors.New("to is required")
	// ErrBadTimeout is returned for a timeout outside 1 to 900 seconds
	ErrBadTimeout = errors.New("timeout must be between 1 and 900 seconds")
	// ErrTimeout is returned when the time limit ends the call
	ErrTimeout = errors.New("the call passed its time limit")
	// ErrExists is returned when the target exists and overwrite is off
	ErrExists = errors.New("the file already exists on the server: set overwrite to replace it")
	// ErrNotAFile is returned when get or delete is given a folder or a special file
	ErrNotAFile = errors.New("not a regular file")
	// ErrTooLarge is returned when a remote file is over the size limit
	ErrTooLarge = fmt.Errorf("the file is larger than the limit of %d bytes", maxFile)
	// ErrTooLargeInline is returned when a file read without a file key is over 1 MiB
	ErrTooLargeInline = errors.New("the file is larger than 1 MiB: set file to save it to the object store")
)

// call is one function run on an open connection
type call struct {
	ctx    context.Context
	client *sftp.Client
	input  *workflow.FunctionInput
	files  *files.Store
	path   string
}

type operation func(c *call) (map[string]any, error)

// run connects, runs op and closes the connection.
func (s *sftpPkg) run(op operation) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		out, err := s.do(execInfo, op)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		return workflow.NewFunctionResultSuccessWith(out), nil
	}
}

func (s *sftpPkg) do(execInfo *workflow.ExecutionInfo, op operation) (map[string]any, error) {
	input := execInfo.Input
	remote := input.GetStr("path")
	if remote == "" {
		return nil, ErrPathRequired
	}
	timeout, err := timeoutFrom(input)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(execInfo.Context(), timeout)
	defer cancel()

	conn, err := sshconn.Dial(ctx, input, s.conn)
	if err != nil {
		return nil, timeoutOr(ctx, err)
	}
	defer func() { _ = conn.Close() }()
	client, err := sftp.NewClient(conn)
	if err != nil {
		return nil, timeoutOr(ctx, fmt.Errorf("start sftp: %w", err))
	}
	defer func() { _ = client.Close() }()

	out, err := op(&call{ctx: ctx, client: client, input: input, files: s.files, path: remote})
	if err != nil {
		return nil, timeoutOr(ctx, err)
	}
	return out, nil
}

func timeoutFrom(input *workflow.FunctionInput) (time.Duration, error) {
	if input.Get("timeout") == nil {
		return defaultTimeout, nil
	}
	// Check the range in seconds first: a huge value would overflow time.Duration.
	secs := input.GetInt("timeout")
	if secs < 1 || secs > int(maxTimeout/time.Second) {
		return 0, ErrBadTimeout
	}
	return time.Duration(secs) * time.Second, nil
}

// timeoutOr names the time limit as the cause when it closed the connection under err.
func timeoutOr(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	return err
}

func boolInput(input *workflow.FunctionInput, name string) bool {
	v, _ := input.Get(name).(bool)
	return v
}

func list(c *call) (map[string]any, error) {
	pattern := c.input.GetStr("pattern")
	if _, err := path.Match(pattern, ""); err != nil {
		return nil, fmt.Errorf("pattern %q: %w", pattern, err)
	}
	limit := c.input.GetInt("limit")
	if limit <= 0 {
		limit = defaultListLimit
	}
	infos, err := c.client.ReadDirContext(c.ctx, c.path)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", c.path, err)
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].Name() < infos[j].Name() })
	entries := make([]any, 0, min(limit, len(infos)))
	truncated := false
	for _, info := range infos {
		if matched, _ := path.Match(pattern, info.Name()); pattern != "" && !matched {
			continue
		}
		if len(entries) == limit {
			truncated = true
			break
		}
		entries = append(entries, map[string]any{
			"name": info.Name(), "path": path.Join(c.path, info.Name()), "type": entryType(info.Mode()),
			"size": info.Size(), "modified": info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	return map[string]any{"entries": entries, "count": len(entries), "truncated": truncated}, nil
}

func entryType(mode fs.FileMode) string {
	switch {
	case mode.IsRegular():
		return "file"
	case mode.IsDir():
		return "dir"
	default:
		return "other"
	}
}

func get(c *call) (map[string]any, error) {
	key := c.input.GetStr("file")
	limit, tooLarge := maxFile, ErrTooLarge
	if key == "" {
		limit, tooLarge = maxInline, ErrTooLargeInline
	} else if _, err := files.CleanKey(key); err != nil {
		return nil, err
	}
	data, err := download(c, limit, tooLarge)
	if err != nil {
		return nil, err
	}
	name := path.Base(c.path)
	contentType := mime.TypeByExtension(path.Ext(name))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	out := map[string]any{"name": name, "contentType": contentType, "size": len(data)}
	switch {
	case key != "":
		saved, err := c.files.Put(c.ctx, key, data)
		if err != nil {
			return nil, err
		}
		out["file"] = saved
	case utf8.Valid(data):
		out["content"] = string(data)
	default:
		out["contentBase64"] = base64.StdEncoding.EncodeToString(data)
	}
	return out, nil
}

func download(c *call, limit int64, tooLarge error) ([]byte, error) {
	// Opening a pipe or a device could block, so look first.
	info, err := c.client.Stat(c.path)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", c.path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("get %s: %w", c.path, ErrNotAFile)
	}
	if info.Size() > limit {
		return nil, tooLarge
	}
	f, err := c.client.Open(c.path)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", c.path, err)
	}
	defer func() { _ = f.Close() }()
	// The size a server reports can be wrong, so the limit also applies to what arrives.
	w := &limitedBuffer{limit: limit, err: tooLarge}
	if _, err := f.WriteTo(w); err != nil {
		if errors.Is(err, tooLarge) {
			return nil, tooLarge
		}
		return nil, fmt.Errorf("get %s: %w", c.path, err)
	}
	return w.buf.Bytes(), nil
}

// limitedBuffer keeps what is written to it and fails with err past limit bytes.
type limitedBuffer struct {
	buf   bytes.Buffer
	limit int64
	err   error
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if int64(b.buf.Len()+len(p)) > b.limit {
		return 0, b.err
	}
	return b.buf.Write(p)
}

func put(c *call) (map[string]any, error) {
	data, err := c.files.Load(c.ctx, c.input.GetStr, files.Source{Key: "file", Text: "content", Base64: "contentBase64"})
	if err != nil {
		return nil, err
	}
	if err := createParent(c, c.path); err != nil {
		return nil, err
	}
	overwrite := boolInput(c.input, "overwrite")
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if !overwrite {
		if err := refuseExisting(c, c.path); err != nil {
			return nil, err
		}
		flags = os.O_WRONLY | os.O_CREATE | os.O_EXCL
	}
	f, err := c.client.OpenFile(c.path, flags)
	if err != nil {
		return nil, fmt.Errorf("put %s: %w", c.path, err)
	}
	if _, err := f.ReadFrom(bytes.NewReader(data)); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("put %s: %w", c.path, err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("put %s: %w", c.path, err)
	}
	return map[string]any{"path": c.path, "size": len(data)}, nil
}

func createParent(c *call, target string) error {
	if !boolInput(c.input, "createDirs") {
		return nil
	}
	if err := c.client.MkdirAll(path.Dir(target)); err != nil {
		return fmt.Errorf("create folder %s: %w", path.Dir(target), err)
	}
	return nil
}

func refuseExisting(c *call, target string) error {
	_, err := c.client.Lstat(target)
	if err == nil {
		return fmt.Errorf("%s: %w", target, ErrExists)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check %s: %w", target, err)
	}
	return nil
}

func move(c *call) (map[string]any, error) {
	to := c.input.GetStr("to")
	if to == "" {
		return nil, ErrToRequired
	}
	if err := createParent(c, to); err != nil {
		return nil, err
	}
	rename := c.client.Rename
	if boolInput(c.input, "overwrite") {
		rename = c.client.PosixRename
	} else if err := refuseExisting(c, to); err != nil {
		return nil, err
	}
	if err := rename(c.path, to); err != nil {
		return nil, fmt.Errorf("move %s to %s: %w", c.path, to, err)
	}
	return map[string]any{"path": to}, nil
}

// remove deletes one file. Folders are refused, so a wrong path cannot take a tree with it.
func remove(c *call) (map[string]any, error) {
	info, err := c.client.Lstat(c.path)
	if err != nil {
		return nil, fmt.Errorf("delete %s: %w", c.path, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("delete %s: %w", c.path, ErrNotAFile)
	}
	if err := c.client.Remove(c.path); err != nil {
		return nil, fmt.Errorf("delete %s: %w", c.path, err)
	}
	return map[string]any{"path": c.path}, nil
}
