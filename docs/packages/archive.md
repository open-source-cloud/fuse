# Archive

Package id: `fuse/pkg/archive`

| Function | What it does |
| --- | --- |
| `zip-read` | Reads the text files inside a ZIP |

## zip-read

Inputs: `file` (a [file key](sheet.md#files)) or `contentBase64`, `match` (which files to read, by name
without folder, such as `*.xml`; case is ignored) and `encoding` (`utf-8`, `latin1` or `windows-1252`).

Output: `entries` (a list of `name`, `size` and `text`, in the order of the ZIP), `count` and `skipped`
(files that did not match). `entries` goes into `data/map` or `system/foreach`.

- Nothing is written to disk, so a name such as `../a.txt` has no effect.
- The files read may unzip to at most 64 MiB in total, and a ZIP may list at most 50,000 files.
- A file that is not text fails the node, and so does a ZIP with a password. Use `match` to leave images out.
- A login or error page saved as a `.zip` fails with "not a readable ZIP".
