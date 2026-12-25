# Document

Package id: `fuse/pkg/document`

Makes PDF, Word and PowerPoint files from Markdown. The text can be a template that is filled with
data, so one template makes every invoice, report or proposal. Everything runs inside the engine,
with nothing to install. For spreadsheets, see the [sheet package](sheet.md).

| Function | Makes | Extra output |
| --- | --- | --- |
| `to-pdf` | A PDF | `missingCharacters` |
| `to-docx` | A Word document, with Word's own headings, lists and tables, so it can be edited | |
| `to-pptx` | A PowerPoint presentation, 16:9 | `slides` |

## Input

| Input | Default | Meaning |
| --- | --- | --- |
| `markdown` | | The text |
| `template` | | Object store key of a Markdown file, used when `markdown` is not set |
| `data` | | Values for the `{{...}}` parts of the text |
| `output` | | Key to write the file to, relative to `files/`. Without it the file comes back in `contentBase64`, up to 1 MiB |
| `title`, `author` | first heading | The file's properties |
| `footer` | | Text at the bottom of each page |
| `pageNumbers` | `true` | Number the pages |
| `pageSize` | `a4` | `a4` or `letter`. PDF and Word |
| `landscape` | `false` | PDF and Word |
| `header` | | Text at the top of each page. PDF and Word |

Output: `file` or `contentBase64`, and `size`.

## Markdown

Headings, bold, italic, strikethrough, links, lists, quotes, code, rules and tables with aligned
columns. HTML is kept as text, except for `<br>`. A line with `<!-- pagebreak -->` starts a new
page.

`![Logo](brand/logo.png)` adds a PNG or JPEG from the object store. Pictures from the web are not
downloaded.

## Data

The syntax is Go's [text/template](https://pkg.go.dev/text/template):

```markdown
# Invoice {{.number}}

For **{{.client}}**, due on {{date .due "02/01/2006"}}.

| Item | Total |
| --- | ---: |
{{range .items}}| {{.name}} | R$ {{number .total 2 "pt-BR"}} |
{{end}}
```

| Function | What it does |
| --- | --- |
| `number value decimals "language"` | Writes a number the way the language does (default `en-US`) |
| `date value "layout"` | Writes a date such as `2026-12-23` with a [Go layout](https://pkg.go.dev/time#Layout) |
| `join ", " list` | Joins a list |
| `markdown value` | Uses a value as Markdown. Others are plain text, so a `*` or `\|` in a name changes nothing |

A field that is not in `data` fails the node, also when there is no `data` at all, so a document never goes out with a blank by
mistake. Write a real `{{` as `{{"{{"}}`. Do not put values inside code, where the escapes of plain text would show.

`define`, `block`, `template`, `print` and `call` are not available. The ranges of a template may
turn 1,000,000 times in total, and the filled text may have 4 MiB.

## Slides

A heading `#` or `##`, a rule `---` or a page break starts a slide. If the first slide has only a
`#` title and up to two paragraphs, it is a cover. Text and one picture go side by side. The font
gets smaller, down to 14 points, to fit the slide, and what still does not fit goes to another
slide with the same title. One paragraph longer than a whole slide is not split.

## Fonts

PDFs use the [Go fonts](https://go.dev/blog/go-fonts), which are built in and cover Latin, Greek
and Cyrillic. Other letters, such as emoji or Chinese, are written as `?` and listed in
`missingCharacters`. Word and PowerPoint files name Calibri and Consolas, and the program that opens
them picks the font for the rest.
