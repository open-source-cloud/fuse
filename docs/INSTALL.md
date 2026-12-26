# Install Fuse

On macOS or Linux, on Intel, AMD or ARM processors:

```bash
curl -fsSL https://docs.uranus.com.br/install.sh | sh
```

[The script](../scripts/install.sh) downloads the `fuse` program (about 55 MB) of the
[latest release](https://github.com/open-source-cloud/fuse/releases/latest), checks it against the
checksum of the release and puts it in `/usr/local/bin`, where every shell finds it. It asks for your
password only when your user cannot write there.

Start the engine:

```bash
fuse --version
fuse server
```

It answers at `http://localhost:9090` and keeps everything in memory, so it is gone when you stop it.
[The other commands and options](CLI.md) show how to use a database.

## Update

Run the same command again. A `fuse server` that is running goes on with the old version until you
restart it. Read the [release notes](https://github.com/open-source-cloud/fuse/releases) first:
"Before you upgrade" says what changes. [Versions](VERSIONS.md) explains the numbers and how to go back.

## Choose the version or the folder

| Variable | Default | What it does |
| --- | --- | --- |
| `FUSE_VERSION` | The latest release | The release to install. v0.36.0 is the first one with programs to download |
| `FUSE_INSTALL_DIR` | `/usr/local/bin` | The folder of the program |

The variables go after the `|`, because the script reads them, not `curl`:

```bash
curl -fsSL https://docs.uranus.com.br/install.sh | FUSE_VERSION=0.36.0 FUSE_INSTALL_DIR="$HOME/.local/bin" sh
```

## What is not in the program

`fuse` is one file and needs nothing else to run. Three features use another program:

- **Reading scans with `ocr/tesseract`** needs [Tesseract](https://tesseract-ocr.github.io/tessdoc/Installation.html)
  on the machine: `brew install tesseract`, or `sudo apt install tesseract-ocr`. Add the languages you
  read. The Docker image has it, with English and Portuguese. The other functions of the
  [OCR package](packages/ocr.md) do not need it.
- **Editing video, audio and images with `media`** needs [FFmpeg](https://ffmpeg.org/download.html) on the machine:
  `brew install ffmpeg`, or `sudo apt install ffmpeg`. The Docker image does not have it. The
  [media package](packages/media.md) says how to add it. Its `animate` function also needs a browser, on the same
  machine or on another.
- **Browser steps** run in a separate worker, which this script does not install.

Reading and writing PDF files needs nothing more.

## Install by hand

Each [release](https://github.com/open-source-cloud/fuse/releases) has one file per system
(`fuse_linux_amd64.tar.gz`, `fuse_linux_arm64.tar.gz`, `fuse_darwin_amd64.tar.gz` and
`fuse_darwin_arm64.tar.gz`, where `darwin` is macOS) and `checksums.txt`:

```bash
curl -fsSLO https://github.com/open-source-cloud/fuse/releases/latest/download/fuse_linux_amd64.tar.gz
curl -fsSLO https://github.com/open-source-cloud/fuse/releases/latest/download/checksums.txt
sha256sum --check --ignore-missing checksums.txt
tar -xzf fuse_linux_amd64.tar.gz fuse
sudo mv fuse /usr/local/bin/
```

On Windows, use the script inside WSL, or [Docker](../README.md#quick-start).

## Uninstall

```bash
sudo rm /usr/local/bin/fuse
```
