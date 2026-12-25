#!/bin/sh
# Installs the fuse program from the GitHub releases, or updates it. See docs/INSTALL.md.
#
#   curl -fsSL https://docs.uranus.com.br/install.sh | sh
#
# FUSE_VERSION      release to install, such as 0.36.0 (default: the latest)
# FUSE_INSTALL_DIR  folder of the program (default: /usr/local/bin)
set -eu

repo="https://github.com/open-source-cloud/fuse"

fail() {
	echo "fuse: $*" >&2
	exit 1
}

fetch() {
	curl -fsSL --retry 3 --proto '=https' --tlsv1.2 "$@"
}

detect_os() {
	case "$(uname -s)" in
	Linux) echo linux ;;
	Darwin) echo darwin ;;
	*) fail "there is no program for $(uname -s). Use the Docker image: docker run --rm -p 9090:9090 uranustechnologies/fuse" ;;
	esac
}

detect_arch() {
	# A shell under Rosetta says x86_64 on an Apple silicon Mac.
	if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then
		echo arm64
		return
	fi
	case "$(uname -m)" in
	x86_64 | amd64) echo amd64 ;;
	aarch64 | arm64) echo arm64 ;;
	*) fail "there is no program for $(uname -m), only for amd64 and arm64" ;;
	esac
}

# The latest release is read from where its page redirects, because the GitHub API limits anonymous calls.
latest_tag() {
	url="$(fetch -o /dev/null -w '%{url_effective}' "$repo/releases/latest")" || fail "could not reach $repo"
	case "$url" in
	*/releases/tag/v*) echo "${url##*/}" ;;
	*) fail "could not find the latest release at $repo/releases" ;;
	esac
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	else
		fail "sha256sum or shasum is needed to check the download"
	fi
}

# Everything is in a function that the last line calls, so a download cut in the middle runs nothing.
main() {
	command -v curl >/dev/null 2>&1 || fail "curl is needed"
	command -v tar >/dev/null 2>&1 || fail "tar is needed"

	os="$(detect_os)"
	arch="$(detect_arch)"
	if [ -n "${FUSE_VERSION:-}" ]; then
		tag="v${FUSE_VERSION#v}"
	else
		tag="$(latest_tag)"
	fi
	dir="${FUSE_INSTALL_DIR:-/usr/local/bin}"
	file="fuse_${os}_${arch}.tar.gz"

	tmp="$(mktemp -d)"
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM

	echo "Downloading fuse $tag for $os/$arch"
	fetch -o "$tmp/checksums.txt" "$repo/releases/download/$tag/checksums.txt" ||
		fail "release $tag has no programs to download. If it is new, try again in a few minutes. See $repo/releases"
	fetch -o "$tmp/$file" "$repo/releases/download/$tag/$file" || fail "could not download $file of $tag"

	want="$(awk -v file="$file" '$2 == file { print $1 }' "$tmp/checksums.txt")"
	got="$(sha256 "$tmp/$file")"
	if [ -z "$want" ] || [ "$want" != "$got" ]; then
		fail "the checksum of $file does not match. Nothing was installed"
	fi
	tar -xzf "$tmp/$file" -C "$tmp" fuse
	chmod 755 "$tmp/fuse"

	# sudo only when this user cannot write to the folder, or create it.
	sudo=""
	if ! mkdir -p "$dir" 2>/dev/null || [ ! -w "$dir" ]; then
		command -v sudo >/dev/null 2>&1 ||
			fail "cannot write to $dir. Run as root, or choose a folder with FUSE_INSTALL_DIR"
		echo "Installing to $dir needs your password"
		sudo="sudo"
		sudo mkdir -p "$dir"
	fi
	# Copied beside the old program and renamed over it, because a running program cannot be written to.
	$sudo cp "$tmp/fuse" "$dir/.fuse.new"
	$sudo chmod 755 "$dir/.fuse.new"
	$sudo mv -f "$dir/.fuse.new" "$dir/fuse"

	version="$("$dir/fuse" --version)" || fail "$dir/fuse was installed but does not run"
	echo "Installed $version in $dir/fuse"

	found="$(command -v fuse || true)"
	if [ -z "$found" ]; then
		echo "$dir is not in your PATH. Add it with: export PATH=\"$dir:\$PATH\""
	elif [ "$found" != "$dir/fuse" ]; then
		echo "Another fuse comes first in your PATH: $found"
	fi
	echo "Start it with: fuse server"
}

main
