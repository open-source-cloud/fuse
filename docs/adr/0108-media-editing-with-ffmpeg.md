# 0108. Media editing with the FFmpeg program

- Status: Proposed
- Date: 2026-12-26
- Deciders: FUSE maintainers

## Context and Problem Statement

Workflows that create content need to put clips, images, narration, music and captions together, cut and convert audio,
and make covers. Video work uses much more CPU, memory and disk than anything else the engine does, the files may come
from anyone, and Fuse often runs in a container with one CPU and 2 GB. What does the editing, how does a workflow
ask for it, and how is the engine protected?

## Decision Drivers

- A video must not stop the engine or the other workflows on the same machine.
- A hostile file must not read other files, reach the network or see the engine's secrets.
- Someone who never used FFmpeg, or an AI agent, must be able to write the workflow.
- No GPL code in the binary or the image that the project ships ([ADR-0045](0045-pdf-and-ocr.md)).

## Considered Options

- **The FFmpeg program, behind functions that describe the result**
- **One function that takes FFmpeg arguments**
- **FFmpeg compiled to WebAssembly, or linked through cgo**
- **Remotion, or another editor that draws the video in a browser**
- **A hosted editing API**

## Decision Outcome

Chosen option: **the FFmpeg program, behind functions that describe the result**, because it is the fastest and most
complete tool, it is installed almost everywhere, and a separate process can be limited and killed.

- `render` takes a list of scenes, and the length of each comes from its narration. `audio`, `frame`, `image` and
  `info` do the rest. No input reaches FFmpeg as an argument without being checked.
- **Memory does not grow with the video.** One command with all scenes needed 1.0 GB for 12 Full HD clips, and 1.3 GB
  with transitions. The video is encoded in parts, each scene and each transition alone, with at most two clips open,
  and the parts are joined without encoding again. Sound is mixed in one pass.
- **Limits**: one node at a time, 1 GB of memory, 4 GB of temporary disk, 30 minutes, and lower priority than the
  engine. Memory and file size are limits of the operating system on the process (Linux). FFmpeg can stop
  forever when a thread cannot start, so its log is watched and it is killed at the first sign of missing memory.
- **Files** are copied into a folder of the node. FFmpeg may only open files, and only in a short list of
  formats without playlists, since a playlist can name any other file or address.
- **The Fuse image does not have FFmpeg.** The Alpine package is built with GPL parts, and adds 120 MB that
  most people do not need. `deploy/media/Dockerfile` adds it in one step. Without it, the functions fail with a
  message that says what to install, and `fuse doctor` tells.
- Captions are drawn with Go Bold (BSD license), which is in the binary, so they look the same on every server.

### Consequences

- Good: a workflow or an agent makes a finished vertical video with one node and no account anywhere.
- Good: a run that is cut short starts again from files that did not change.
- Bad: the engine and FFmpeg share the machine. Heavy use needs more CPUs, or a worker of its own later.
- Bad: people who use the image have to build another one to edit media.
- Bad: H.264 is covered by patents in some countries, and whoever distributes FFmpeg has to look at that.
- Bad: outside Linux there is no memory limit.
- Bad: no effects beyond the ones listed. Generated pictures and voices come from other packages.

## Pros and Cons of the Options

### One function that takes FFmpeg arguments

- Good: everything FFmpeg can do.
- Bad: arguments can read any file of the server, write anywhere and open connections. Checking them safely is
  not realistic.
- Bad: every workflow has to solve colors, loudness and synchronization again.

### FFmpeg in WebAssembly or through cgo

- Good: WebAssembly isolates it, as for PDF.
- Bad: many times slower without the processor's vector instructions. With cgo, a bug in a decoder stops
  the engine.

### Remotion, or another editor that draws in a browser

- Good: rich motion graphics.
- Bad: needs a browser and Node.js, and Remotion asks companies above a size for a paid license.

### A hosted editing API

- Good: no load on the server.
- Bad: every file leaves the server, and each minute is charged. It can be another package.

## More Information

- Usage: [docs/packages/media.md](../packages/media.md)
- `internal/packages/functions/media`, `deploy/media/Dockerfile`
- [FFmpeg license](https://ffmpeg.org/legal.html), [Alpine package](https://pkgs.alpinelinux.org/package/v3.25/community/x86_64/ffmpeg)
- [ADR-0053](0053-alpine-runtime-image.md) on the image
