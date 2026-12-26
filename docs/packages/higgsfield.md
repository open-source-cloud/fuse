# Higgsfield

Package id: `fuse/pkg/higgsfield`

Makes images, video and audio with the models of the [Higgsfield API](https://docs.higgsfield.ai), and saves the files
in the object store.

| Function | What it does |
| --- | --- |
| `estimate` | Tells what a generation costs. It is free |
| `generate` | Makes the files, waits for them and saves them |

## Key and money

Create a key in the [Higgsfield console](https://console.higgsfield.ai) and save its two parts in a
[credential](../DEPLOYMENT.md#secrets). `apiKey` is both, joined by a colon:

```json
{"source": "schema", "mapTo": "apiKey", "value": "{{credential:higgsfield.keyId}}:{{credential:higgsfield.keySecret}}"}
```

The API has a balance of its own, apart from a Higgsfield subscription.

Every generation is paid, so `generate` needs `maxUsd`, the most it may cost. Fuse asks the price first. When it is
higher, the node fails and nothing is made. The limit is for one generation, not for the workflow: a loop over 10
scenes with `maxUsd` of 0.50 may spend 5 dollars.

## Inputs

```json
{
  "model": "meta/muse-video-2.0/reference-to-video",
  "prompt": "Slow camera move around the bottle in @Image1, soft morning light",
  "files": {"image_urls": ["ads/bottle.png"]},
  "params": {"duration": 6, "aspect_ratio": "9:16"},
  "maxUsd": 1.5,
  "output": "ads/scene-1"
}
```

| Input | Meaning |
| --- | --- |
| `apiKey` | The key id and the key secret, joined by a colon |
| `model` | The endpoint ID, from the page of the model in Higgsfield's documentation |
| `prompt` | Sent as the parameter `prompt` |
| `params` | The other parameters of the model. Each model has its own, listed on its page |
| `files` | Files the model works on: the parameter that takes the address, and a file key or a list of them. PNG, JPEG, WebP, GIF, WAV or MP4, up to `FILES_MAX_SIZE_MB` |
| `maxUsd` | Only for `generate` |
| `output` | Only for `generate`. The key to write to. The extension comes from the file that was made, and several files get `-1`, `-2` and so on |

`estimate` returns `usd`. `generate` returns `file` (the first key), `files`, `usd` (the price asked before) and
`requestId`. Use `file` in the next node, since the extension depends on the model.

## When something fails

- **Higgsfield could not make it**: Fuse starts it again, up to 3 times. Failed ones are not charged.
- **The moderation refused it**: the node fails at once. It is not charged.
- **The step runs again**, after an error or a restart: it sends the same `Idempotency-Key` and gets the generation that
  was already made, without paying again. To get another picture for the same prompt, start a new run.
- **Nothing after one hour**: a generation still in line is canceled and not charged. One that has started goes on, and
  running the step again gets it.

The addresses of files sent to a model are kept under `higgsfield/uploads/` in the object store, because a step that runs
again has to send the same ones.

Higgsfield deletes what it made after 7 days. The copies in the object store stay.

## AI agents

The functions are not offered to `ai/agent` as tools, because they take the key as input and cost money. Use them as
workflow nodes.
