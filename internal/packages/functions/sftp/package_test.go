package sftp_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/sftp"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn/sshtest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fixture struct {
	t      *testing.T
	server *sshtest.Server
	store  *files.Store
	pkg    *workflow.Package
	dir    string
}

func newFixture(t *testing.T) *fixture {
	store := cloudtest.NewStore()
	return &fixture{
		t: t, server: sshtest.Start(t, nil), store: store, dir: t.TempDir(),
		pkg: sftp.New(store, sshtest.AllowLoopback()),
	}
}

func (f *fixture) path(name string) string { return filepath.Join(f.dir, name) }

func (f *fixture) write(name string, data []byte) {
	f.t.Helper()
	require.NoError(f.t, os.WriteFile(f.path(name), data, 0o600))
}

func (f *fixture) run(fn string, data map[string]any) workflow.FunctionOutput {
	f.t.Helper()
	return cloudtest.Run(f.t, f.pkg, fn, f.server.Input(data))
}

func (f *fixture) ok(fn string, data map[string]any) map[string]any {
	f.t.Helper()
	out := f.run(fn, data)
	require.Equal(f.t, workflow.FunctionSuccess, out.Status, out.Data)
	return out.Data
}

func (f *fixture) fails(fn string, data map[string]any, want error) {
	f.t.Helper()
	out := f.run(fn, data)
	require.Equal(f.t, workflow.FunctionError, out.Status, out.Data)
	assert.Contains(f.t, out.Data["error"], want.Error())
}

func TestList_FiltersSortsAndLimits(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"b.xml", "a.xml", "c.xml", "notes.txt"} {
		f.write(name, []byte("12345"))
	}
	require.NoError(t, os.Mkdir(f.path("old"), 0o750))

	all := f.ok("list", map[string]any{"path": f.dir})
	assert.Equal(t, 5, all["count"])
	assert.Equal(t, "dir", all["entries"].([]any)[4].(map[string]any)["type"])

	some := f.ok("list", map[string]any{"path": f.dir, "pattern": "*.xml", "limit": 2})
	assert.Equal(t, true, some["truncated"])
	first := some["entries"].([]any)[0].(map[string]any)
	assert.Equal(t, "a.xml", first["name"])
	assert.Equal(t, f.path("a.xml"), first["path"])
	assert.Equal(t, "file", first["type"])
	assert.Equal(t, int64(5), first["size"])
	assert.NotEmpty(t, first["modified"])

	assert.Equal(t, workflow.FunctionError, f.run("list", map[string]any{"path": f.dir, "pattern": "[a"}).Status)
}

func TestGet_ToFileAndInline(t *testing.T) {
	f := newFixture(t)
	big := make([]byte, 3<<20)
	for i := range big {
		big[i] = byte(i % 251)
	}
	f.write("big.pdf", big)
	f.write("t.txt", []byte("olá"))
	f.write("bin", []byte{0xff, 0x00})

	out := f.ok("get", map[string]any{"path": f.path("big.pdf"), "file": "in/big.pdf"})
	assert.Equal(t, "in/big.pdf", out["file"])
	assert.Equal(t, "big.pdf", out["name"])
	assert.Equal(t, "application/pdf", out["contentType"])
	assert.Equal(t, len(big), out["size"])
	saved, err := f.store.Get(context.Background(), "in/big.pdf")
	require.NoError(t, err)
	assert.Equal(t, big, saved)

	assert.Equal(t, "olá", f.ok("get", map[string]any{"path": f.path("t.txt")})["content"])
	assert.Equal(t, "/wA=", f.ok("get", map[string]any{"path": f.path("bin")})["contentBase64"])

	f.fails("get", map[string]any{"path": f.path("big.pdf")}, sftp.ErrTooLargeInline)
	f.fails("get", map[string]any{"path": f.dir}, sftp.ErrNotAFile)
	f.fails("get", map[string]any{"path": f.path("t.txt"), "file": "../x"}, files.ErrInvalidKey)
}

func TestPut_NeedsOverwriteToReplace(t *testing.T) {
	f := newFixture(t)
	_, err := f.store.Put(context.Background(), "out/r.csv", []byte("a,b\n"))
	require.NoError(t, err)
	target := f.path("2026/12/r.csv")

	assert.Equal(t, workflow.FunctionError, f.run("put", map[string]any{"path": target, "file": "out/r.csv"}).Status)
	out := f.ok("put", map[string]any{"path": target, "file": "out/r.csv", "createDirs": true})
	assert.Equal(t, 4, out["size"])

	f.fails("put", map[string]any{"path": target, "content": "x"}, sftp.ErrExists)
	f.ok("put", map[string]any{"path": target, "content": "x", "overwrite": true})
	data, err := os.ReadFile(target) //nolint:gosec // test path
	require.NoError(t, err)
	assert.Equal(t, "x", string(data))
}

func TestMove_NeedsOverwriteToReplace(t *testing.T) {
	f := newFixture(t)
	f.write("a", []byte("a"))
	f.write("b", []byte("b"))

	f.fails("move", map[string]any{"path": f.path("a"), "to": f.path("b")}, sftp.ErrExists)
	f.ok("move", map[string]any{"path": f.path("a"), "to": f.path("b"), "overwrite": true})
	f.ok("move", map[string]any{"path": f.path("b"), "to": f.path("done/b"), "createDirs": true})

	data, err := os.ReadFile(f.path("done/b"))
	require.NoError(t, err)
	assert.Equal(t, "a", string(data))
	assert.NoFileExists(t, f.path("a"))
}

func TestDelete_RefusesFolders(t *testing.T) {
	f := newFixture(t)
	f.write("a", []byte("a"))
	require.NoError(t, os.Mkdir(f.path("empty"), 0o750))

	f.ok("delete", map[string]any{"path": f.path("a")})
	assert.NoFileExists(t, f.path("a"))
	f.fails("delete", map[string]any{"path": f.path("empty")}, sftp.ErrNotAFile)
	assert.DirExists(t, f.path("empty"))
	assert.Equal(t, workflow.FunctionError, f.run("delete", map[string]any{"path": f.path("gone")}).Status)
}

func TestRun_ChecksInputsAndNetwork(t *testing.T) {
	f := newFixture(t)
	f.fails("list", nil, sftp.ErrPathRequired)
	f.fails("list", map[string]any{"path": "/", "timeout": 901}, sftp.ErrBadTimeout)
	f.fails("list", map[string]any{"path": "/", "timeout": 0}, sftp.ErrBadTimeout)

	f.pkg = sftp.New(f.store, sshconn.Options{})
	f.fails("list", map[string]any{"path": "/"}, sshconn.ErrAddressBlocked)
}
