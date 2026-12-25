# 0096. Publish workflows from files with diff and apply

- Status: Accepted
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Teams want to keep their workflows in Git, see in a pull request what a change does and publish it with the
merge. The API can check and save one workflow at a time, but nothing compares a folder with an engine.

## Decision Drivers

- The engine needs no access to a repository, and no restart.
- Saving over the API or MCP stays possible.
- A mistake in a folder must not delete a workflow that runs.

## Considered Options

- Two commands of `fuse` that call the HTTP API.
- An engine that reads a Git repository.
- Workflows inside the image of the engine.

## Decision Outcome

**Two commands**: `fuse diff <folder>` and `fuse apply <folder>`.

- The engine checks every file before the first save.
- A file is compared in the form the engine would save it in, with the active version. When the engine knows a
  field that the command does not, the command stops: it could call a changed file unchanged.
- Apply does not delete. The diff lists the workflows that have no file.
- `PUT /v1/schemas/{schemaID}` takes a `comment` for the new version, so a version can name its commit.
- `POST /v1/schemas/{schemaID}/validate` now needs only the `read` scope. It saves nothing, and a job that
  runs on pull requests should not hold a key that can write.
- CI runs the commands from the Docker image of the engine. Releases get no separate binaries for now.

### Consequences

- Good: works with any CI, and from a laptop.
- Good: an apply that stopped halfway is finished by the next one.
- Bad: the saves are not one transaction, so for a moment some workflows are new and others are old.
- Bad: a change made on the engine between the diff and the apply is replaced. Its version is kept.

## Pros and Cons of the Options

- **Engine reads Git**: publishes on its own, but needs credentials of the repository and hides failures from the
  pull request.
- **Inside the image**: one artifact, but every change of a workflow is a deploy.

## More Information

Code: `internal/app/cli/publish.go`. Guide: [Keep workflows in Git](../WORKFLOWS-IN-GIT.md).
