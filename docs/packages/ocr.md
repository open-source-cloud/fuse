# OCR

Package id: `fuse/pkg/ocr`

Reads text from scanned PDFs and pictures. For a PDF that already has text, the
[PDF package](pdf.md) is faster and exact; its `needsOcr` output tells which one a file needs.

| Function | Runs | Files | Works in |
| --- | --- | --- | --- |
| `tesseract` | The [Tesseract](https://github.com/tesseract-ocr/tesseract) program (Apache-2.0), on the server | PDF, PNG, JPEG | The container image, or any server with `tesseract` installed |
| `datalab` | The [Datalab](https://www.datalab.to) API | PDF, images, Office files | Everywhere, with an API key |
| `datalab-extract` | The Datalab API | PDF, images, Office files | Everywhere, with an API key |

Laravel Cloud builds the engine without the container image, so `tesseract` answers there that it is
not installed. Use the `datalab` functions on it.

The functions run in the background and are not offered to `ai/agent` as tools.

## `tesseract`

Inputs: `file` or `contentBase64`, `password`, `pages`, `output` and `pageMarkers`, as in the
[PDF package](pdf.md#input), and:

| Input | Default | Meaning |
| --- | --- | --- |
| `languages` | `por+eng` | Language codes joined with `+`. The image has `por` and `eng` |
| `dpi` | `300` | Resolution PDF pages are drawn at |
| `layout` | `3` | Tesseract page segmentation mode: 3 automatic, 1 also turns rotated pages, 4 one column, 6 one block, 11 sparse text |

Output: `text`, `pages` (`page`, `text`, `confidence`), `pageCount`, `confidence` (0 to 100, the
average of the words), `size`, and `file` when `output` is set. The text has lines and paragraphs
but no headings or tables.

At most 1000 pages are read in one node, and 3 minutes are given to each page.

To add a language, build an image on top of this one with the Alpine package
`tesseract-ocr-data-<language>`.

## `datalab`

Sends the file to Datalab and waits for the Markdown. Datalab charges for each page and keeps the
result for about a day, so check that the documents may be sent to it.

Inputs: `apiKey` (map it from a credential), `file` or `contentBase64`, `pages` (PDF only), `mode`
(`lite`, `fast`, `balanced` or `accurate`, default `balanced`), `output` and `pageMarkers`.

Output: `markdown`, `pages`, `pageCount`, `qualityScore` (0 to 5), `costCents`, `requestId`, `size`,
and `file` when `output` is set. Pictures are not kept.

A check that fails is tried again. A file is sent again only when Datalab refuses it for being
busy, since a job that was accepted is charged.

## `datalab-extract`

Takes the same file inputs, `apiKey`, `mode` (`fast`, `balanced` or `accurate`) and `schema`, a JSON
Schema. Returns `data`, `pageCount`, `costCents` and `requestId`.

## Settings

| Variable | Default | Meaning |
| --- | --- | --- |
| `OCR_TESSERACT_PATH` | `tesseract` | Program to run, looked up in `PATH` |
| `OCR_TIMEOUT` | `30m` | Time limit for one node |
| `OCR_MAX_CONCURRENT` | `2` | Tesseract processes at the same time. Each uses one CPU |

## Safety

Tesseract gets no shell, no file name and none of the engine's environment variables. Files sent by
users are decoded first, PDFs in the sandbox and pictures in Go, and Tesseract only receives the
pixels, up to 40 million for each page. The Datalab key is only sent to Datalab's own host.
