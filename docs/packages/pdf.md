# PDF

Package id: `fuse/pkg/pdf`

Reads PDF files as text or Markdown, draws pages as images, and splits and joins files. It uses
[PDFium](https://pdfium.googlesource.com/pdfium/) (Apache-2.0) through
[go-pdfium](https://github.com/klippa-app/go-pdfium) (MIT), compiled to WebAssembly and built into
the engine. There is nothing to install, so it works in the container image, on Laravel Cloud and
in a local build. See [ADR-0045](../adr/0045-pdf-and-ocr.md).

For scanned pages, which hold no text, use the [OCR package](ocr.md).

## Functions

| Function | What it does | Output |
| --- | --- | --- |
| `info` | Counts pages and finds the ones that need OCR | `pageCount`, `pagesWithoutText`, `pagesWithImages`, `needsOcr`, `metadata` |
| `to-text` | Reads the plain text, in the order the file stores it, or by columns with `columns` | `text`, `pages` |
| `to-markdown` | Reads the text as Markdown | `markdown`, `pages` |
| `to-images` | Draws pages as gray PNG files | `images` (`page`, `file`, `width`, `height`, `dpi`), `count` |
| `extract-pages` | Makes a PDF with some of the pages | `file` or `contentBase64`, `pageCount`, `size` |
| `merge` | Joins PDFs | `file` or `contentBase64`, `pageCount`, `size` |

### Input

| Input | Meaning |
| --- | --- |
| `file` | Object store key, relative to `files/` |
| `contentBase64` | The file inline, used when `file` is not set |
| `password` | For an encrypted PDF. Map it from a credential |
| `pages` | Pages to use, from 1: `1-3,7`, or `5-` for page 5 to the end. Default all |
| `output` | Key to write the result to |
| `pageMarkers` | For `to-text` and `to-markdown`: write a line `{N}` and 48 dashes before each page, with N from 0 |
| `columns` | For `to-text`: read the columns of a page one after the other, by their position. Use it when a page comes with the right column first. Default `false` |

`to-images` also takes `dpi` (36 to 600, default 150) and `prefix`. `merge` takes `files`, a list
of up to 100 keys, and has no password input.

### Long files

Node outputs are saved with the run, so a text over 1 MiB is not returned inline: the node fails
and asks for `output`. With `output`, the result has the `file` key and leaves out the text and
`pages`. A new PDF is returned inline up to 1 MiB.

## How `to-markdown` works

It uses the position and the font of the text, not a model, so the same file always gives the same
Markdown and nothing leaves the server.

- **Columns** are read one after the other. Titles and tables that cross them stay in their place.
- **Headings** come from the size compared with the body text (`#` to `###`). A short line that is
  all bold at body size becomes `####`.
- **Tables** are rows of cells that line up. The first row is written as the header.
- **Spaces** that the file has inside a word, but that do not show on the page, are left out. This
  applies to `to-text` too.
- **Lists** with bullets become `- `. Lines of a paragraph are joined, and so are words split by a
  hyphen at the end of a line.

It is a best effort. Merged cells, tables whose cells hold long text, and pages with an unusual
layout can come out wrong. For those, use `ocr/datalab`.

## Limits

Each file is read in its own sandbox with no access to disk or network.

| Variable | Default | Meaning |
| --- | --- | --- |
| `PDF_TIMEOUT` | `5m` | Time limit for one file |
| `PDF_MAX_MEMORY_MB` | `512` | Memory limit for one file |
| `PDF_MAX_CONCURRENT` | `2` | Files read at the same time. Others wait |

Files are read up to 100 MiB, or `FILES_MAX_SIZE_MB`. The first PDF after the server starts takes a few seconds more, while
PDFium is compiled. A page is drawn with up to 40 million pixels: for a larger one the resolution
is lowered, and `dpi` in the result tells the one used.

## Example: OCR only when it is needed

`info`, `to-text` and `to-markdown` can choose the next node by `needsOcr`. Here `read` is
`fuse/pkg/pdf/to-markdown`, `ocr` is `fuse/pkg/ocr/tesseract` and `use-text` is whatever uses the
text. These are the two edges that leave `read`:

```json
[
  {
    "id": "scanned",
    "from": "read",
    "to": "ocr",
    "conditional": { "name": "scanned", "value": true },
    "input": [
      { "source": "flow", "variable": "start.file", "mapTo": "file" },
      { "source": "flow", "variable": "read.pagesWithoutText", "mapTo": "pages" }
    ]
  },
  {
    "id": "digital",
    "from": "read",
    "to": "use-text",
    "conditional": { "name": "digital", "value": false },
    "input": [{ "source": "flow", "variable": "read.markdown", "mapTo": "text" }]
  }
]
```

Write both edges: the condition of an edge that leaves a node alone is not checked.
`pagesWithoutText` can be mapped straight to `pages`, so only the scanned pages are read again.

`pagesWithImages` lists the pages that have text and images that cover 5% of the page or more, such
as a table published as a picture. The text inside them is not read, and `needsOcr` stays false
because many are only photos or ads. To read them too, map `pagesWithImages` to `pages` of an `ocr`
function. A logo or a seal is under the limit.
