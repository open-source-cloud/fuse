# Archive

Package id: `fuse/pkg/archive`

| Function | What it does |
| --- | --- |
| `zip-read` | Reads the text files inside a ZIP |
| `zip-write` | Makes a ZIP out of stored files, text or base64 |

## zip-read

Inputs: `file` (a [file key](sheet.md#files)) or `contentBase64`, `match` (which files to read, by name
without folder, such as `*.xml`; case is ignored) and `encoding` (`utf-8`, `latin1` or `windows-1252`).

Output: `entries` (a list of `name`, `size` and `text`, in the order of the ZIP), `count` and `skipped`
(files that did not match). `entries` goes into `data/map` or `system/foreach`.

- Nothing is written to disk, so a name such as `../a.txt` has no effect.
- The files read may unzip to at most 64 MiB in total, and a ZIP may list at most 50,000 files.
- A file that is not text fails the node, and so does a ZIP with a password. Use `match` to leave images out.
- A login or error page saved as a `.zip` fails with "not a readable ZIP".

## zip-write

Inputs: `entries` (the files, in order) and `output` (the [file key](sheet.md#files) to write the ZIP to;
without it the ZIP comes back in `contentBase64`, up to 1 MiB).

Each item of `entries` is a file key, or an object with a `name` and one content:

| Field | What it is |
| --- | --- |
| `name` | Name in the ZIP, with folder: `notes/1.xml`. Needed for `text` and `contentBase64`. A `file` without it keeps the last part of its key |
| `file` | File key of a stored file of any type |
| `text` | Text, written as UTF-8 |
| `contentBase64` | A small binary file in base64 |

```json
{
  "entries": [
    "invoices/2027-001.pdf",
    { "name": "xml/2027-001.xml", "file": "invoices/2027-001.xml" },
    { "name": "readme.txt", "text": "Invoices of January" }
  ],
  "output": "exports/january.zip"
}
```

Output: `file` or `contentBase64`, `size` (of the ZIP, in bytes) and `count`. `file` goes into an
attachment of `email/send` or into `sftp/put`.

- The `entries` of `zip-read`, the `images` of `pdf/to-images` and the `attachments` of `email/parse`
  can be passed as they are.
- The files may add up to at most 100 MiB before they are zipped, or `FILES_MAX_SIZE_MB`, and a ZIP may
  have at most 50,000 files.
- Two files with the same name fail the node, and so does an empty list or a name that starts with `/`
  or has `..`.
- A ZIP with a password is not supported.
