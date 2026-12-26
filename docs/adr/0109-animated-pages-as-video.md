# 0109. Animated pages as video

- Status: Proposed
- Date: 2026-12-26
- Deciders: FUSE maintainers

## Context and Problem Statement

`render` ([ADR-0108](0108-media-editing-with-ffmpeg.md)) puts clips and images one after the other. The videos people
expect today move all the time: type, screens and charts in one shot, on the beat of the music. FFmpeg filters cannot
do that well. What draws those videos, and where does it run?

## Decision Drivers

- The quality of a motion designer's work, with the brand of whoever uses it.
- The same video on a slow server and on a fast one.
- A page may come from an AI agent, so it must not reach the network or the engine.
- No license that charges companies above a size, and no new program in the Fuse image.

## Considered Options

- **A web page, filmed frame by frame in a Chromium that runs apart**
- **Remotion**
- **HyperFrames**
- **A drawing library in Go**

## Decision Outcome

Chosen option: **a web page, filmed frame by frame in a Chromium that runs apart**, because CSS, canvas and WebGL can
draw anything, people and agents know how to write them, and the engine only needs to speak the DevTools protocol.

- `animate` takes a template and its data, or a page. The template `reel` covers the common case without any code.
- **Time belongs to Fuse.** A script loaded first replaces the clock, timers, `requestAnimationFrame` and random numbers
  of the page, and moves its CSS animations. Each frame waits until the page has drawn it.
- **The browser is not in the image.** Fuse connects to `MEDIA_BROWSER_URL`: a `headless-shell` container, or a hosted
  browser. Two tabs share the frames, and FFmpeg encodes them as they come, so nothing is kept in memory or on disk.
- **The page has no network.** Every request is answered by Fuse from the files of the node, or refused. The content
  policy closes WebSocket, WebRTC and new windows, which do not go through that. Each video has its own browser context.
- **Google Fonts are the one exception, and Fuse gets them.** A page links to them by their usual address, and `reel`
  and the captions of `render` take the name of a family. Fuse answers for `fonts.googleapis.com` and
  `fonts.gstatic.com` only, keeps each file for the length of the video, and stops when a font is missing: the browser
  would draw with another one and say nothing. No font is part of the repository.
- The video has no sound. `render` adds it, so there is one place that mixes audio.

### Consequences

- Good: any look, and one workflow makes the video again with other texts, prices or languages.
- Good: motion blur, by drawing each frame many times.
- Bad: one more service to run. Without it, `animate` says what is missing and the other functions work.
- Bad: a second of video takes from one to several seconds of work, since there is no graphics card.
- Bad: a clip inside a page does not follow the clock.
- Bad: `reel` needs to reach Google Fonts, unless `brand.font` is one of its files. A page could also write a little of
  its data in the address of a font, which only Google would see.

## Pros and Cons of the Options

### Remotion

- Good: mature, with a large collection of examples.
- Bad: needs Node.js and React on the server, and a paid license for companies above a size.

### HyperFrames

- Good: the same idea, under Apache-2.0.
- Bad: needs Node.js next to the engine, and is made to be used from a command line.

### A drawing library in Go

- Good: no browser.
- Bad: text, shadows, images and easing would have to be written and maintained here, and nobody could bring a page.

## More Information

- Usage: [docs/packages/media.md](../packages/media.md#animate)
- `internal/packages/functions/media/animate.go`, `page.go`, `fonts.go`, `devtools.go` and `motion/`
