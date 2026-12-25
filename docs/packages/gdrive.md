# Google Drive

Package id: `fuse/pkg/gdrive`

Lists, reads, writes, moves and trashes files on Google Drive, including shared drives.

Files move through the engine object store by key, as in the other packages (see
[Files](sheet.md#files)). `gdrive/get` with `file` followed by `sheet/xlsx-read` reads a workbook
from Drive without the data passing through the node payloads.

## Functions

| Function | Inputs | Output |
| --- | --- | --- |
| `list` | `folderId`, `nameContains`, `contentType`, `limit` (default 1000) | `entries` (`fileId`, `name`, `type`, `contentType`, `size`, `modified`, `link`), `count`, `truncated` |
| `get` | `fileId`, `file`, `exportAs` | `file` (object store key it was saved to) or `content` / `contentBase64` (up to 1 MiB), `name`, `contentType`, `size` |
| `put` | `folderId`, `name`, `file` or `content` or `contentBase64`, `contentType`, `overwrite` | `fileId`, `name`, `contentType`, `size`, `link` |
| `move` | `fileId`, `folderId`, `name` (one or both) | as `put` |
| `create-folder` | `folderId` (the parent), `name` | `folderId`, `name`, `link`, `created` |
| `trash` | `fileId` | as `put` |

Drive works with ids, not paths. The id of a file or folder is the long part of its link
(`https://drive.google.com/drive/folders/<id>`). `root` is the top folder of the account's own
drive. `list` does not go into subfolders; `type` is `file` or `dir`.

Google Docs, Sheets and Slides have no bytes of their own, so `get` converts them. `exportAs` takes
`pdf`, `docx`, `xlsx`, `csv`, `pptx`, `txt` or a content type. Without it, a document comes as
`docx`, a spreadsheet as `xlsx` and a presentation as `pptx`. Google limits an export to 10 MB.

Drive lets two files in a folder have the same name. So that a node that runs twice does not leave
two copies, `put` refuses a name that is taken unless `overwrite` is true, and then replaces the
content of that file, keeping its id and link. `create-folder` returns the folder that is already
there. Two nodes doing this at the same moment can still both create one.

`trash` can be undone from the Drive trash. No function deletes for good.

Files are read and written up to 100 MiB, and a call has two minutes.

## Credentials

Map them from a credential (ADR-0031) on the edge, never as literals:

```json
{"source": "credential", "variable": "google-drive.serviceAccountJson", "mapTo": "serviceAccountJson"}
```

Either:

- `serviceAccountJson`: a service account key. Share the folder with the account's e-mail address.
  A service account has no storage of its own, so it can only create files in a shared drive, or
  as a user with `subject` (needs domain-wide delegation in Google Workspace).
- `clientId`, `clientSecret` and `refreshToken`: an OAuth client and the refresh token of a user
  who allowed the `https://www.googleapis.com/auth/drive` scope.

Turn on the Google Drive API in the Google Cloud project of the account or client. The service
account signs in with the read-only scope in `list` and `get`. A node without a credential fails:
the server's own Google identity is never used.

## AI agents

No gdrive function is offered to `ai/agent` as a tool, because each one takes a key or a token as
input. Use them as workflow nodes.
