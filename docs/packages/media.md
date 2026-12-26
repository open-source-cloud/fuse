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
| `captionStyle` | | `position` (`bottom`, `middle`, `top`), `size` (percentage of the shorter side), `color`, `outline`, `uppercase` and `font` (key of a `.ttf` or `.otf` file) |
| `logo` | | Image to put over a corner |
| `logoPosition` | `top-right` | `top-right`, `top-left`, `bottom-right` or `bottom-left` |
| `logoWidth` | `15` | Percentage of the width of the picture |

Output: `file`, `duration`, `width`, `height`, `hasAudio`, `size`, and `scenes` with the `start` and `duration` of
each one in the video.

The video is H.264 with AAC sound, which phones, browsers and social networks play. Captions become part of the
picture, and in an upright video they stay above the bottom fifth, where apps put their buttons. Use `caption` in the
scenes or `captions`: with both, both are shown. Give a font of your own for text the included one does not have, such
as Chinese.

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

FFmpeg runs on the same machine as the engine, with a lower priority. A video is encoded in parts with at most two
clips open, so more scenes take more time but not more memory. For many videos a day, give Fuse a machine
with more CPUs, and raise `MEDIA_THREADS`.

## Safety

FFmpeg gets no shell and none of the engine's environment variables. It only opens files copied from the object store
into a folder of its own, which is deleted at the end, and only in the formats listed here. A playlist or an SVG that
names other files or addresses is refused.

## Limits

- Videos up to 4096 x 2304 pixels, and images up to 50 million pixels.
- HDR clips, which some phones record, lose their brightness and look pale. Turn HDR off in the camera.
- There is no editing by hand. For that, take the result to a video editor.
