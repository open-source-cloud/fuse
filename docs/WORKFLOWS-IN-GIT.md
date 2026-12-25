# Keep workflows in Git

Keep the JSON files of your workflows in a repository, review a change in a pull request and publish it
with the merge. Two commands do it, over the HTTP API of a running engine:

```bash
export FUSE_API_KEY=...
fuse diff workflows --server https://fuse.example.com
fuse apply workflows --server https://fuse.example.com --comment "commit 1a2b3c4"
```

On your computer, [`fuse servers`](CLI.md#fuse-servers) saves the address and the key, and then
`fuse diff workflows` is enough.

`fuse diff` shows what a publish would change, and changes nothing:

```
new: send-invoice (workflows/send-invoice.json)
changed: daily-report (workflows/daily-report.json)
--- engine/daily-report
+++ workflows/daily-report.json
@@ -12,5 +12,5 @@
   "triggerConfig": {
     "cron": {
-      "expression": "0 8 * * *"
+      "expression": "0 7 * * *"
     },

only on the engine, left as they are: old-report
1 new, 1 changed, 12 unchanged
```

`fuse apply` prints the same, then saves the new and the changed workflows. The engine keeps running: what
is already running ends on the version it started with, and new executions use the new one.

- The folder is read with its subfolders, without hidden ones. Every `.json` file in it must be a workflow,
  and each `id` may appear once. The name of a file does not matter.
- Every file is [checked](API.md#validate-schema) by the engine first. When one has an error, nothing is
  published. `--strict` treats warnings as errors.
- Files are compared with the active version. The order of the fields and spaces are not differences.
- A workflow without a file is never deleted or changed.
- A workflow that is [turned off](API.md#turn-a-workflow-off-and-on) stays off when a new version is published.
  One that was deleted on the engine and still has a file is new again, and turned on: delete its file too.
- A change made directly on the engine shows in the next diff, and the next apply replaces it with the file.
  The replaced version stays in the engine: `GET /v1/schemas/{schemaID}/versions` lists them, with the `--comment`
  of each publish.
- If a save fails halfway, run apply again: it goes on with what is missing.
- `fuse diff` exits with an error for a problem in a file or a call that failed, not because there are
  differences.
- Use the `fuse` of the version of your engine.

`fuse diff` needs a key with the `read` scope, and `fuse apply` one with `read` and `write`:

```bash
fuse api-keys create workflows-diff --scopes read
fuse api-keys create workflows-apply --scopes read,write
```

## GitHub Actions

The Docker image has the `fuse` program, so there is nothing to install.

1. Copy [publish-workflows.yml](../examples/github-actions/publish-workflows.yml) to `.github/workflows/` of the
   repository with the files, and set the version of your engine in `FUSE_IMAGE`.
2. Add the variable `FUSE_URL`, the address of the engine. GitHub must be able to reach it.
3. Add the secret `FUSE_READ_KEY`.
4. Create the environment `production`, allow only the branch `main` in it, and add the secret
   `FUSE_WRITE_KEY` there. A pull request can change the file of the action, so it must not reach this key.

A pull request then shows the differences in the summary of its run, and the merge publishes them. Pull
requests from forks get no secrets, so their diff fails.

The diff shows the workflow that is on the engine. If a workflow has data that the readers of the
repository may not see, leave the pull request job out.

Decision: [ADR-0096](adr/0096-publish-workflows-from-files.md).
