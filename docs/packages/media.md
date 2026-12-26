# Media

Package id: `fuse/pkg/media`

Makes and edits videos, audio and images on the server, with [FFmpeg](https://ffmpeg.org). A workflow says what
it wants, such as scenes, music and captions, and never writes FFmpeg arguments.

| Function | What it does |
| --- | --- |
| `info` | Tells the kind, length, size in pixels and formats of a file |
| `render` | Makes a video from clips, images, narration, music, captions and a logo |
| `audio` | Joins, cuts and converts audio, or takes the sound out of a video |
| `frame` | Takes one image from a video, for a cover |
| `image` | Resizes, converts and puts a logo on an image |
| `animate` | Turns an animated web page, or a ready template, into a video |

FFmpeg is a separate program, and the functions say so when it is missing.

| Where Fuse runs | How to get FFmpeg |
| --- | --- |
| Your machine | `brew install ffmpeg`, or `sudo apt install ffmpeg` |
| Docker and Kubernetes | Build [`deploy/media/Dockerfile`](../../deploy/media/Dockerfile), which adds it to the Fuse image |
| Laravel Cloud | Turn on the [FFmpeg add-on](https://cloud.laravel.com/docs/build-add-ons) and deploy again |

`fuse doctor` tells whether it was found. The package was tested with FFmpeg 6.1 and 9.1.

Files are keys of the object store, and results are written to it. The functions run in the background, and a step
that was cut short by a restart runs again from the start.

## `render`

```json
{
  "scenes": [
    {"file": "shorts/opening.png", "voice": "shorts/voice-1.wav", "caption": "Three things nobody tells you."},
    {"file": "shorts/screen.mp4", "start": 12, "duration": 6, "fit": "blur", "volume": 0},
    "shorts/closing.png"
  ],
  "aspect": "9:16",
  "motion": "zoom-in",
  "transition": "fade",
  "music": "shorts/music.mp3",
  "logo": "brand/logo.png",
  "output": "shorts/final.mp4"
}
```

A scene is the key of a file, or an object:

| Field | Default | Meaning |
| --- | --- | --- |
| `file` | | A video, or a PNG, JPEG or WebP image |
| `start` | `0` | Second of the clip to start at |
| `duration` | the voice, the rest of the clip, or 4 for an image | Seconds on the screen |
| `voice` | | Narration of this scene |
| `caption` | | Text shown while the scene speaks. A long text is split into several captions |
| `volume` | `1` | Volume of the clip, 0 to 2 |
| `fit`, `motion` | the ones of the video | The same as below, for this scene only |

| Input | Default | Meaning |
| --- | --- | --- |
| `scenes` | | Up to 100 scenes, in order |
| `output` | | Key to write to. It ends with `.mp4` |
| `aspect` | `9:16` | `9:16`, `16:9`, `1:1` or `4:5` |
| `resolution` | `1080` | Pixels of the shorter side, 240 to 2160. Above 1440, set `MEDIA_MAX_MEMORY_MB` to 2048 |
| `fps` | `30` | Frames per second, 10 to 60 |
| `fit` | `crop` | How a picture of another shape fills the frame: `crop` cuts the sides, `pad` shows `background`, `blur` shows a blurred copy |
| `motion` | `none` | How images move: `none`, `zoom-in` or `zoom-out` |
| `background` | `#000000` | Color behind pictures |
| `transition` | `none` | `none`, `fade`, `dissolve`, `fade-black`, `fade-white`, `slide-left`, `slide-right`, `slide-up`, `slide-down`, `wipe-left`, `wipe-right`, `circle` or `zoom` |
| `transitionDuration` | `0.5` | Seconds, 0.1 to 3 |
| `voice` | | One narration for the whole video. The last scene stays until it ends |
| `music` | | Repeats until the end, where it fades out |
| `musicVolume` | `0.3` | 0 to 2 |
| `ducking` | `true` | Lowers the music while a voice speaks |
| `loudness` | `-14` | Loudness of the whole video in LUFS. `0` leaves it as it is |
| `captions` | | Key of an `.srt` or `.vtt` file, or a list of `{"start": 0, "end": 2.5, "text": "..."}` |
| `captionStyle` | | `position` (`bottom`, `middle`, `top`), `size` (percentage of the shorter side), `color`, `outline`, `uppercase` and `font`: the name of a font of [Google Fonts](https://fonts.google.com), or the key of a `.ttf` or `.otf` file |
| `logo` | | Image to put over a corner |
| `logoPosition` | `top-right` | `top-right`, `top-left`, `bottom-right` or `bottom-left` |
| `logoWidth` | `15` | Percentage of the width of the picture |

Output: `file`, `duration`, `width`, `height`, `hasAudio`, `size`, and `scenes` with the `start` and `duration` of
each one in the video.

The video is H.264 with AAC sound, which phones, browsers and social networks play. Captions become part of the
picture, and in an upright video they stay above the bottom fifth, where apps put their buttons. Use `caption` in the
scenes or `captions`: with both, both are shown. For text the included font does not have, name one
that has it in `captionStyle.font`. Chinese, Japanese and Korean need a font file, because Google Fonts sends those in
small parts, which captions cannot use.

## `animate`

Films an animated page, one frame at a time, so the movement is smooth on a slow machine too. The result has no sound:
use it as a scene of `render`, which adds narration and music. It needs a browser, see [below](#the-browser).

```json
{
  "data": {
    "brand": {"name": "Acme", "background": "#10233f", "text": "#ffffff", "accent": "#ffd34d", "soft": "#e8eefc"},
    "bpm": 100,
    "scenes": [
      {"type": "text", "text": "Your shop\nnever *sleeps*."},
      {"type": "list", "title": "Every night", "items": ["Counts the stock", "Orders what is missing", "Tells you what sold"]},
      {"type": "phone", "title": "On your phone", "images": ["home.png", "report.png"], "captions": ["Today", "This month"]},
      {"type": "bars", "title": "Orders", "bars": [{"label": "Mon", "value": 12}, {"label": "Tue", "value": 31}]},
      {"type": "end", "tagline": "Open while you rest", "logo": "logo.png"}
    ]
  },
  "files": {"home.png": "shorts/home.png", "report.png": "shorts/report.png", "logo.png": "brand/logo.png"},
  "output": "shorts/motion.mp4"
}
```

| Input | Default | Meaning |
| --- | --- | --- |
| `output` | | Key to write to. It ends with `.mp4` |
| `template` | `reel` | A ready animation. Its texts and scenes go in `data` |
| `html` | | A page of your own instead: its HTML, or the key of an `.html` file |
| `data` | | What the page shows. The page reads it as `fuse.data` |
| `files` | | Images, fonts and other files of the page, as name and key |
| `duration` | the one the page sets | Seconds |
| `aspect`, `resolution`, `fps` | `9:16`, `1080`, `30` | As in `render` |
| `blur` | `1` | Pictures in each frame, 1 to 16. From 4 on, fast movement has the blur of a camera, and the work takes as many times longer. `reel` has it already |

Output: `file`, `duration`, `width`, `height` and `size`.

### The `reel` template

One continuous shot through the scenes, on the beat of `bpm` (default 120). Words between `*stars*` get the accent
color. `seconds` changes the length of any scene.

| `type` | Fields |
| --- | --- |
| `text` | `text`, with a line break between lines. A text alone, instead of an object, is the same |
| `list` | `title`, `items` |
| `images` | `title`, `images` (names in `files`) |
| `phone` | `title`, `images`, and `captions` (one for each image) or `caption` |
| `number` | `title`, `value`, `prefix`, `suffix`, `decimals`, `label`, and `percent` for how much of the ring to fill |
| `bars` | `title`, `bars` (`label`, `value`, `highlight`), `prefix`, `suffix`, `decimals` |
| `end` | `name`, `logo`, `tagline`. Only as the last scene |

`brand` takes `name`, `logo`, `background`, `text`, `accent`, `soft` (the color of cards, a white that goes with the background when you leave it out) and `font`: the name of a font of [Google Fonts](https://fonts.google.com), such as `Poppins` (default `Lexend`), or a file in `files`.
`locale`, such as `pt-BR`, is how numbers are written.

### A page of your own

The page is 1080 CSS pixels on its shorter side. Animate it with CSS, with `requestAnimationFrame`, or by drawing on a
canvas: its clock moves only when Fuse asks for the next frame.

```html
<h1 id="title"></h1>
<img src="files/photo.jpg">
<script>
  document.getElementById('title').textContent = fuse.data.title;
  fuse.duration = 6;                    // seconds, if the input does not say
  fuse.ready = document.fonts.load('700 90px Brand'); // a promise to wait for
  fuse.onFrame = seconds => draw(seconds);            // called for every frame
</script>
```

Fonts of [Google Fonts](https://fonts.google.com) work by their usual address, with nothing to download first:

```html
<link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Caveat:wght@700">
<style>h1 { font: 700 90px Caveat }</style>
```

Fuse gets them for the page, so the server must reach `fonts.googleapis.com` and `fonts.gstatic.com`. When a font does
not exist or does not arrive, the function fails and says which. For text on a canvas, wait for the font with
`document.fonts.load`, as above.

`fuse` also has `files`, `width`, `height`, `fps` and `time`. The page finds its files at `files/<name>` and, besides
those fonts, reaches nothing else: put libraries such as GSAP or three.js in `files`. A video inside the page does not follow the clock, so
use its frames as images, or put it in `render`.

### The browser

`animate` draws in a Chromium. Where one is installed next to Fuse, set `MEDIA_BROWSER_PATH` to the program, such as
`/usr/bin/chromium`. It starts for each video and closes at the end.

For one that runs apart, set `MEDIA_BROWSER_URL` to its address:

| Where | Address |
| --- | --- |
| Docker Compose | `make media-up` starts one at `http://localhost:9222` |
| Kubernetes, or another machine | The address of a [`chromedp/headless-shell`](https://hub.docker.com/r/chromedp/headless-shell) container started with `--disable-gpu`, port 9222 |
| [Cloudflare Browser Run](https://developers.cloudflare.com/browser-run/) | `wss://api.cloudflare.com/client/v4/accounts/<account id>/browser-run/devtools/browser?keep_alive=600000`, with an API token in `MEDIA_BROWSER_TOKEN` |

Whoever reaches that port controls the browser, so never publish it.

On four cores without a graphics card, a second of the `reel` in Full HD at 30 frames takes about 3 seconds. The
container emulates a graphics card unless it gets `--disable-gpu`, and then takes about 17.

## `audio`

Joins `files` in order. Each is a key, or an object with `file`, `start`, `duration` and `volume`. A video gives its
sound.

| Input | Default | Meaning |
| --- | --- | --- |
| `files` | | Up to 100 |
| `output` | | Ends with `.mp3`, `.m4a`, `.wav`, `.flac` or `.ogg`, which decides the format |
| `loudness` | `0` | In LUFS, such as `-16` for podcasts. `0` leaves it as it is |
| `channels` | `2` | `1` for mono |
| `sampleRate` | `48000` | In Hz. Speech recognition often wants `16000` and one channel |

Output: `file`, `duration` and `size`.

## `frame` and `image`

`frame` takes `file`, `output` (`.png`, `.jpg` or `.webp`), `at` (the second, default 0), `width` and `quality`.

`image` takes `file`, `output`, `width`, `height`, `fit`, `background`, `quality` and the `logo` inputs of `render`.
With only one of `width` and `height`, the image keeps its shape.

Both return `file`, `width`, `height` and `size`.

## `info`

Takes `file`. Returns `kind` (`video`, `audio` or `image`), `duration`, `width`, `height`, `fps`, `hasAudio`,
`videoCodec`, `audioCodec`, `sampleRate` and `channels`.

## Settings

| Variable | Default | Meaning |
| --- | --- | --- |
| `MEDIA_FFMPEG_PATH`, `MEDIA_FFPROBE_PATH` | `ffmpeg`, `ffprobe` | Programs to run, looked up in `PATH` |
| `MEDIA_MAX_CONCURRENT` | `1` | Nodes that work at the same time. The others wait for their turn |
| `MEDIA_TIMEOUT` | `30m` | Time limit for one node, without the wait |
| `MEDIA_THREADS` | `2` | Threads that encode a video |
| `MEDIA_MAX_MEMORY_MB` | `1024` | Memory FFmpeg may use. Enough for videos up to 1440p; 4K needs 2048. Linux only |
| `MEDIA_MAX_DISK_MB` | `4096` | Temporary files of one node |
| `MEDIA_MAX_DURATION` | `10m` | Longest video or audio a node makes |
| `MEDIA_BROWSER_PATH` | | Chromium of `animate`, on the same machine |
| `MEDIA_BROWSER_SANDBOX` | `true` | `false` starts it without its sandbox, for containers where it says there is no usable one |
| `MEDIA_BROWSER_URL` | | Browser of `animate`, on another machine. It comes before the path |
| `MEDIA_BROWSER_TOKEN` | | Sent to that browser as a bearer token |
| `MEDIA_BROWSER_TABS` | `2` | Tabs that draw one video at the same time |
| `MEDIA_WORKER_URL` | | Address of the machine that does all of this work, see below |
| `MEDIA_WORKER_TOKEN` | | Password between the engine and that machine |

FFmpeg runs on the same machine as the engine, with a lower priority. A video is encoded in parts with at most two
clips open, so more scenes take more time but not more memory. For many videos a day, give Fuse a machine
with more CPUs, and raise `MEDIA_THREADS`.

## On another machine

The engine can stay small and send this work to a machine that only makes videos, and that may sleep while there is none
to make. The workflows do not change.

1. Start the worker on that machine, with FFmpeg, the same `OBJECT_STORE_*` settings as the engine, and a long random
   token. It listens on `PORT` and uses the settings above. It needs no database.

   ```bash
   MEDIA_WORKER_TOKEN=... MEDIA_BROWSER_PATH=/usr/bin/chromium fuse media-worker
   ```

2. Give the engine the address and the same token, and start it again.

   ```bash
   MEDIA_WORKER_URL=https://media.example.com MEDIA_WORKER_TOKEN=... fuse server
   ```

The engine asks about the work every few seconds until it ends. Platforms that stop a machine without requests therefore
keep it on for as long as a video takes, and no longer.
[On Laravel Cloud](../../deploy/laravel-cloud/README.md#videos-on-a-machine-that-sleeps) it costs nothing while it sleeps.

- Run one copy of the worker. To make more videos at a time, raise `MEDIA_MAX_CONCURRENT` in both places.
- A worker that restarts loses what it was doing, and the engine sends it again, three times at most.
- A node fails when the worker does not answer for 5 minutes.
- Use HTTPS outside a private network. Whoever has the token can read and write the files of the engine.
- The worker and the engine need the same version of Fuse, or a newer worker.
- A cancelled workflow does not stop the video that the worker is making.

## Safety

FFmpeg gets no shell and none of the engine's environment variables. It only opens files copied from the object store
into a folder of its own, which is deleted at the end, and only in the formats listed here. A playlist or an SVG that
names other files or addresses is refused.

A page of `animate` runs in the browser with no network, no cookies and no storage of other pages. It gets only the
files the node lists, and the tab closes at the end.

## Limits

- Videos up to 4096 x 2304 pixels, and images up to 50 million pixels.
- HDR clips, which some phones record, lose their brightness and look pale. Turn HDR off in the camera.
- There is no editing by hand. For that, take the result to a video editor.
