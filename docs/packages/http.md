# HTTP

Package id: `fuse/pkg/http`

| Function | What it does |
| --- | --- |
| `request` | Calls an API and returns the body inline |
| `download` | Saves a URL to a file key, for files too large to pass between nodes, or returns a web page as text |

## request

Inputs: `host`, `path`, `method`, `body` (text), `headers`, `timeout` (seconds, default 10), `asText` and
`idempotencyHeader`. Output: `status`, `headers`, `json`, and `body` or `text`. Any answer of the server is a success,
also `404` or `500`, so check `status` with a condition.

`json` is the parsed body when the response says it is JSON. It is an object, a list or a single value, as the service
sent it, so a list goes straight into the `items` of `system/foreach`. For any other answer it is an empty object.

`body` is the raw body, which the next nodes and the API see in base64. For an answer in text, such as a CSV, set
`asText` to `true`: the body then comes in `text`, in UTF-8, whatever the charset of the service. A binary body fails
the node.

A step can run twice, for example when a server stops in the middle of it. So that a payment is made once, requests with
`POST` and `PATCH` carry the header `Idempotency-Key`. Its value is the same each time that step of that run is repeated.
Stripe and many others know it. For a service that uses another name, set `idempotencyHeader`, such as
`X-Idempotency-Key` for Mercado Pago. `none` sends no key. A header with that name in `headers` wins.
[What Fuse guarantees](../GUARANTEES.md) says what to do when the service knows no such key.

## download

Inputs: `url`, `file` (the key to save to, see [files](sheet.md#files)), `headers`, `timeout`
(seconds for the whole download, default 60, at most 600) and `maxBytes`. An existing file under the key is replaced.

The download goes to the store in parts, so its size does not depend on the memory of the server. By
default it stops at the [file limit](sheet.md#files), 100 MiB unless `FILES_MAX_SIZE_MB` changes it,
since most nodes cannot read a larger file. For one that reads in parts, such as `sheet/csv-read` with
`output: file`, set `maxBytes` higher, up to `FILES_MAX_STREAM_SIZE_MB` (10240 MiB).

Output: `file`, `size`, `sha256` (in hexadecimal), `contentType` and `status`. The next node reads the file by its key.
A bucket that [refuses HTML](sheet.md#files) makes the step fail when the answer is a web page.

To read a web page, set `asText` to `true` instead of `file`. The body comes in the output `text`, in
UTF-8, and no file is saved: some buckets, such as those of Laravel Cloud, do not accept HTML files.
The text is stored with the execution, so `maxBytes` is 1 MiB by default and at most 10 MiB here.
A binary body fails the node.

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
