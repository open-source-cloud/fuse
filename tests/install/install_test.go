// Package install tests scripts/install.sh with a curl that reads a folder instead of GitHub.
package install

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeCurl answers the page of the latest release and copies the files of $RELEASES.
const fakeCurl = `#!/bin/sh
while [ $# -gt 1 ]; do
	[ "$1" = -o ] && out="$2"
	shift
done
case "$1" in
*/releases/latest) printf %s "https://github.com/open-source-cloud/fuse/releases/tag/v$LATEST" ;;
*) cp "$RELEASES/${1#*/releases/download/}" "$out" 2>/dev/null || exit 22 ;;
esac
`

type installer struct {
	t        *testing.T
	releases string
	bin      string
	dir      string
}

func newInstaller(t *testing.T) *installer {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the script is for Linux and macOS")
	}
	root := t.TempDir()
	i := &installer{t: t, releases: filepath.Join(root, "releases"), bin: filepath.Join(root, "bin"), dir: filepath.Join(root, "to", "install")}
	require.NoError(t, os.MkdirAll(i.bin, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(i.bin, "curl"), []byte(fakeCurl), 0o700)) //nolint:gosec // G306: it has to run
	return i
}

// publish writes a release with a program that only answers its version.
func (i *installer) publish(version string) {
	i.t.Helper()
	dir := filepath.Join(i.releases, "v"+version)
	require.NoError(i.t, os.MkdirAll(dir, 0o750))

	program := []byte("#!/bin/sh\necho fuse version " + version + "\n")
	name := fmt.Sprintf("fuse_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	file, err := os.Create(filepath.Join(dir, name)) //nolint:gosec // G304: a path of the test
	require.NoError(i.t, err)
	zipped := gzip.NewWriter(file)
	archive := tar.NewWriter(zipped)
	require.NoError(i.t, archive.WriteHeader(&tar.Header{Name: "fuse", Mode: 0o755, Size: int64(len(program))}))
	_, err = archive.Write(program)
	require.NoError(i.t, err)
	require.NoError(i.t, archive.Close())
	require.NoError(i.t, zipped.Close())
	require.NoError(i.t, file.Close())

	content, err := os.ReadFile(file.Name())
	require.NoError(i.t, err)
	i.checksums(version, fmt.Sprintf("%x  %s\n", sha256.Sum256(content), name))
}

func (i *installer) checksums(version, content string) {
	i.t.Helper()
	require.NoError(i.t, os.WriteFile(filepath.Join(i.releases, "v"+version, "checksums.txt"), []byte(content), 0o600))
}

func (i *installer) run(latest string, env ...string) (string, error) {
	cmd := exec.Command("sh", "../../scripts/install.sh")
	cmd.Env = append(os.Environ(), "PATH="+i.bin+":"+os.Getenv("PATH"), "RELEASES="+i.releases, "LATEST="+latest, "FUSE_INSTALL_DIR="+i.dir, "FUSE_VERSION=")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (i *installer) installed() string {
	out, _ := exec.Command(filepath.Join(i.dir, "fuse"), "--version").Output() //nolint:gosec // G204: a program of the test
	return string(out)
}

func TestInstall_LatestThenUpdate(t *testing.T) {
	i := newInstaller(t)
	i.publish("1.0.0")
	i.publish("1.1.0")

	out, err := i.run("1.0.0")
	require.NoError(t, err, out)
	assert.Equal(t, "fuse version 1.0.0\n", i.installed())
	assert.Contains(t, out, "is not in your PATH")

	out, err = i.run("1.1.0")
	require.NoError(t, err, out)
	assert.Equal(t, "fuse version 1.1.0\n", i.installed())
}

func TestInstall_ChosenVersion(t *testing.T) {
	for _, version := range []string{"1.0.0", "v1.0.0"} {
		i := newInstaller(t)
		i.publish("1.0.0")
		i.publish("1.1.0")

		out, err := i.run("1.1.0", "FUSE_VERSION="+version)
		require.NoError(t, err, out)
		assert.Equal(t, "fuse version 1.0.0\n", i.installed())
	}
}

func TestInstall_WrongChecksumKeepsTheOldProgram(t *testing.T) {
	i := newInstaller(t)
	i.publish("1.0.0")
	i.publish("1.1.0")
	_, err := i.run("1.0.0")
	require.NoError(t, err)

	name := fmt.Sprintf("fuse_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	for _, checksums := range []string{"", fmt.Sprintf("%064d  %s\n", 0, name)} {
		i.checksums("1.1.0", checksums)
		out, err := i.run("1.1.0")
		require.Error(t, err)
		assert.Contains(t, out, "checksum")
		assert.Equal(t, "fuse version 1.0.0\n", i.installed())
	}
}

func TestInstall_ReleaseWithoutPrograms(t *testing.T) {
	i := newInstaller(t)

	out, err := i.run("1.0.0")
	require.Error(t, err)
	assert.Contains(t, out, "release v1.0.0 has no programs to download")
	assert.NoFileExists(t, filepath.Join(i.dir, "fuse"))
}
