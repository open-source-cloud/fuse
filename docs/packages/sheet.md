# Spreadsheet

Package id: `fuse/pkg/sheet`

Reads and writes CSV and XLSX files, since that is where most small business data starts.
CSV uses Go's `encoding/csv`; XLSX uses [excelize](https://github.com/xuri/excelize).

## Files

Files are passed by key through the object store (ADR-0019), so large files never travel inline
in node payloads. Keys are relative paths such as `imports/clientes.csv` and live under the
`files/` prefix of the configured object store (`OBJECT_STORE_DRIVER`). A key cannot start with
`/` or contain `..`, so a node cannot reach engine data.

A file can have up to 100 MiB. `FILES_MAX_SIZE_MB` changes the limit. A file is held in memory while
a node uses it, so give the server room for it. `csv-read` with `output: file` and `http/download`
work in parts instead, up to `FILES_MAX_STREAM_SIZE_MB` (10240).

Some storage providers do not allow HTML files. With `OBJECT_STORE_S3_REJECT_HTML=true`, the `s3`
driver refuses a file named `.html`, `.htm` or `.xhtml`, and any file whose content is an HTML page,
such as an error page downloaded under a `.pdf` name. The step fails with an error and nothing is
uploaded.

Small files can also be passed inline: `content` (CSV text) or `contentBase64` (XLSX). When a
write has no `file`, the result comes back inline the same way.

## Functions

| Function | What it does |
| --- | --- |
| `csv-read` | Reads a CSV into rows |
| `csv-write` | Writes rows to a CSV |
| `xlsx-sheets` | Lists the sheets of a workbook |
| `xlsx-read` | Reads a sheet, or a range of it, into rows |
| `xlsx-write` | Writes rows to a sheet, or appends them to an existing workbook |

### Reading

Inputs: `file` (or `content` / `contentBase64`), `header` (default true), `limit` (default
10000). CSV also takes `delimiter` (`,`, `;`, `\t`) and `encoding` (`utf-8`, `latin1`,
`windows-1252`; exports from Brazilian systems are often `;` and Latin-1). XLSX also takes
`sheet` (default the first one) and `range` (for example `A2:D500`, where the first row of the
range is the header).

Output: `rows`, `columns`, `count` and `truncated`. With `header` the rows are objects keyed by
column name (empty or repeated names become `column_3`, `name_2`); without it they are lists.
Cells are read as text. Empty cells at the end of a row are dropped, and object rows leave out
columns whose cell is empty, so check for a missing key rather than an empty string. Reading is
row by row and stops at `limit` rows or 1,000,000 cells; `truncated` tells you there was more.

`rows` goes straight into `system/foreach` for row by row work, or into `ai/extract` and
`ai/transform`.

### Large CSV files

`csv-read` with `output` set to `file` reads a CSV of any size and writes its rows to a file, holding
one row in memory at a time. It returns `rowsFile`, a reference to that file, in place of `rows`. The
file is described under [large results](sql.md#large-results) of the SQL package. `limit` has no
default here and there is no limit of cells. It needs a header. Set `rowsKey` to keep the file of rows
under a key of yours. Without it the file is deleted with the execution. A read stops after 30 minutes.

### Writing

Inputs: `rows` (objects or lists), `columns` (order of object keys; default is every key,
sorted), `header` (default true) and `file`. CSV takes `delimiter` and `encoding`. XLSX takes
`sheet` (default `Sheet1`) and `append`: with `append`, rows go after the last used row of the
existing workbook at `file`, without a header, and object rows follow the sheet's existing
header unless `columns` is set. If the file does not exist yet it is created with a header.
An append reads the file, adds the rows and writes it back, so two nodes appending to the same
file at the same time can lose one of the writes. Append from one branch at a time, or write
separate files and combine them.

A new XLSX sheet gets columns as wide as their text and a bold header that stays in view and has
filters. Set `style` to false for a plain sheet. `formats` sets the
[format code](https://support.microsoft.com/office/5026bbd6-04bc-48cd-bf33-80f18b4eae68) of columns
by name, for example `{"total": "\"R$\" #,##0.00", "due": "dd/mm/yyyy"}`. In those columns, text such
as `1234.5` or `2026-12-23` becomes a number or a date, so it can be added up and sorted.

CSV also takes `escapeFormulas` (default true): cells that start with `=`, `+`, `-`, `@`, tab
or carriage return get a leading `'`, so a spreadsheet app opening the file does not run them as
formulas. Plain numbers such as `-2` or `+1` are written as they are. Set it to false only when
the rows never come from user input.

Output: `file` or the inline content, `count` (data rows) and `size` in bytes.

## Limits

Files and inline content are read up to 100 MiB (`FILES_MAX_SIZE_MB`), except by `csv-read` with
`output: file`. An XLSX may unzip to at most 64 MiB in total
and 16 MiB per XML part, so a small file that expands to gigabytes is refused.

Before an XLSX is opened, its raw XML is checked: per sheet, the cells up to each row's last used
column may add up to at most 1,000,000 (this also bounds appends, which load the whole sheet), a
sheet may have at most 10,000 merged ranges, one shared string may have at most 32,767 characters
(Excel's own limit), and the shared strings a sheet's cells point to may add up to at most 64 MiB.
A file past any of these fails the node before it is loaded. Parts are decoded in the encoding
they declare (UTF-8, ISO-8859-1 and so on), and an XML part that cannot be parsed fails the node
too, since it cannot be checked.

A read that returns values keeps at most 1,000,000 cells and a row may have at most 1,000 columns (after empty cells
at the end are dropped). A wider row fails the node, so a file with a cell far out to the right
cannot make the engine allocate millions of empty cells.

## Example

Read a customer export, then process each row:

```json
{
  "id": "to-read",
  "from": "trigger",
  "to": "read",
  "input": [
    { "source": "flow", "variable": "trigger.file", "mapTo": "file" },
    { "source": "schema", "value": ";", "mapTo": "delimiter" },
    { "source": "schema", "value": "latin1", "mapTo": "encoding" }
  ]
}
```

where `read` is a node with `"function": "fuse/pkg/sheet/csv-read"`.

## Later

Google Sheets, through its API or through `mcp/call`.
