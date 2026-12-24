# HTTP package (`fuse/pkg/http`)

| Function | What it does |
| --- | --- |
| `request` | Calls an API and returns the body inline |
| `download` | Saves a URL to a file key, for files too large to pass between nodes |

## download

Inputs: `url`, `file` (the key to save to, see [files](sheet.md#files)), `headers`, `timeout`
(seconds for the whole download, default 60, at most 600) and `maxBytes` (default and maximum
the [file limit](sheet.md#files), 100 MiB unless `FILES_MAX_SIZE_MB` changes it). An existing file under the key is replaced.

Output: `file`, `size`, `sha256` (in hexadecimal), `contentType` and `status`. The next node reads the file by its key.
A bucket that [refuses HTML](sheet.md#files) makes the step fail when the answer is a web page.

For a site behind a login form, set `loginUrl` (where the form is sent), `loginUser` and `loginPassword`.
The node sends the form, keeps the cookies of the session while it downloads, and then forgets them.
`loginUserField` and `loginPasswordField` name the fields of the form (default `username` and `password`).
Write the user and the password as [secret references](../adr/0031-settings-secrets-and-environments.md):

```json
{
  "url": "https://files.example.com/reports/2026-12.zip",
  "file": "reports/2026-12.zip",
  "loginUrl": "https://files.example.com/login",
  "loginUser": "{{secret:REPORTS_USER}}",
  "loginPassword": "{{secret:REPORTS_PASSWORD}}",
  "loginUserField": "email"
}
```

A login page that asks for a captcha, a code or a hidden token is not supported. Some sites give a cookie
even when the password is wrong, so check the `contentType` of the file.

- Any status outside 2xx fails the node, and nothing is saved.
- Some servers answer a missing file with an HTML page and status 200. Put a condition on
  `contentType` when that matters.
- After a redirect to another host or scheme, only `Accept`, `Accept-Language` and `User-Agent` are
  sent, so a key in a header stays with the host you named.
- It is not offered to `ai/agent` as a tool, because it can replace files.

The engine makes the request from its own network, as `request` does. Limit egress at the network
when workflow authors are not trusted.
