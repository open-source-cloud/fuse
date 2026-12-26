# ElevenLabs

Package id: `fuse/pkg/elevenlabs`

Makes narration, music and sound effects with the [ElevenLabs API](https://elevenlabs.io/docs), and saves them in the
object store.

| Function | What it does |
| --- | --- |
| `speech` | Reads a text aloud, and tells when each part is said, ready to use as captions |
| `music` | Makes music from a description |
| `soundEffect` | Makes a sound from a description |
| `voices` | Lists the voices of the account. It is free |

## Key

Create an API key in the ElevenLabs settings and save it in a [credential](../DEPLOYMENT.md#secrets). It needs
permission for text to speech, music and sound effects, and to read voices:

```json
{"source": "schema", "mapTo": "apiKey", "value": "{{credential:elevenlabs.apiKey}}"}
```

The audio is paid with the credits of the plan. In ElevenLabs you can give each key a limit of credits, which is the
safest way to keep a workflow from spending too much. Music through the API needs a paid plan.

## `speech`

```json
{
  "text": "[warm] Your shop never sleeps. And now, neither does your stock.",
  "voice": "JBFqnCBsd6RMkjVDRZzb",
  "params": {"voice_settings": {"stability": 0.4, "speed": 1.05}},
  "output": "shorts/voice.mp3"
}
```

| Input | Default | Meaning |
| --- | --- | --- |
| `text` | | What to say. The v3 and v4 models follow directions in brackets, such as `[whispers]` |
| `voice` | | ID of the voice, from `voices` |
| `model` | `eleven_v4` | ID of the [model](https://elevenlabs.io/docs/overview/models) |
| `maxCharacters` | `5000` | A longer text fails before anything is made or charged. Up to 10000 |
| `captionLength` | `40` | Characters in each caption, at most. `1` gives one caption for each word |
| `output` | | Key to write to. It ends with `.mp3` or `.wav`. ElevenLabs gives `.wav` to the Pro plan and up |

Output: `file`, `duration` (seconds until the last word ends), `captions`, `credits` and `requestId`.

`captions` is a list of `{"start": 0, "end": 1.4, "text": "..."}`, without the directions in brackets. A caption ends with
the sentence, at a pause, or when it gets too long.

For a long narration made in parts, give the `requestId` of the parts before, up to 3 and with the closest one last, in
`params`: `{"previous_request_ids": ["..."]}`. The voice then goes on in the same tone. It works for 30 minutes after
the part before, and not with `eleven_v3`.

## `music` and `soundEffect`

| Input | Default | Meaning |
| --- | --- | --- |
| `prompt` | | The music or the sound to make |
| `duration` | the model chooses | Seconds: 3 to 600 for music, 0.5 to 30 for an effect |
| `instrumental` | `true` | Only `music`: without singing |
| `loop` | `false` | Only `soundEffect`: a sound that can repeat without a gap |
| `model` | `music_v2_5`, `eleven_text_to_sound_v3` | ID of the model |
| `output` | | Key to write to. Music ends with `.mp3`, an effect with `.mp3` or `.wav` |

Output: `file`, `credits` and `requestId`.

To write a song section by section, leave `prompt` out and put a
[`composition_plan`](https://elevenlabs.io/docs/api-reference/music/compose) in `params`.

`params` takes other fields of the request, with the names of the ElevenLabs API. The inputs in the tables win over it.

## `voices`

Takes `search` (words in the name, description or labels), `language` (such as `pt`) and `limit` (default 20, up to
100). Returns `voices`, each with `id`, `name`, `category`, `description`, `labels` and `previewUrl`, an address where you
can listen to it. A voice from the ElevenLabs library appears here after you add it to your account.

Clone a voice only with the permission of its owner.

## When something fails

- **ElevenLabs is busy, or has too many requests of your account at once**: Fuse waits and asks again, up to 6 times.
  Each plan has a number of requests at the same time.
- **No credits, a wrong field or a voice that does not exist**: the node fails at once, with the reason ElevenLabs gives.
- **The step runs again**, after an error or a restart: the audio is made and charged again, because ElevenLabs has no
  way to tell a repeated request.

## AI agents

The functions are not offered to `ai/agent` as tools, because they take the key as input. Use them as workflow nodes.
