# 0114. Media work on another machine

- Status: Proposed
- Date: 2026-12-26
- Deciders: Gustavo Bertoi

## Context and Problem Statement

A video keeps a CPU busy for minutes, and needs FFmpeg and Chromium. The media package ran both next to the engine, which
has to be small and always on. An engine that makes a few videos a day then needs a machine sized for videos all day, and
every other workflow gets slower while one is made.

Many platforms run a machine only while it gets requests, and charge nothing while it sleeps. They stop it when no request
came for some minutes, even in the middle of work.

## Decision Drivers

- No cost while there is no video to make.
- The workflows stay the same.
- A machine that sleeps, restarts or runs out of memory does not lose a video, and does not make the engine wait forever.
- Nothing to run besides Fuse.

## Considered Options

- **A worker of the media package, which the engine calls over HTTP**
- **A package worker, as in [ADR-0037](0037-package-workers-over-http.md)**
- **A worker that takes its steps, as in [ADR-0097](0097-workers-that-take-their-steps.md)**
- **A queue service**

## Decision Outcome

Chosen option: **a worker of the media package, which the engine calls over HTTP**.

- `fuse media-worker` is the same program with another command. It has the functions of the package and no workflows, no
  database and no console. The engine sends every media node to `MEDIA_WORKER_URL`, and does the work itself without it.
- The engine sends a node with `PUT /work/{id}` and asks with `GET /work/{id}` until it ends. An answer about running work
  comes after 10 seconds. **These questions are what keeps the machine awake**, for as long as the work takes and no longer.
- The files do not travel in the requests: both sides use the same object store.
- The id comes from the [key of the step](0106-step-keys.md) and its input. An engine that restarts asks for the same work
  and gets the video that was being made. Work that failed runs again when it is sent again.
- The worker keeps its work in memory. After a restart it answers that it does not know the id, and the engine sends the node
  again, up to three times in all. More than that means that the machine is too small for the video, and the node fails saying so.
- A worker that does not answer for 5 minutes fails the node.
- The worker asks for a token and does not start without one. It hides its environment from FFmpeg and Chromium.
- `MEDIA_BROWSER_PATH` starts a Chromium for each `animate` and closes it at the end, so one machine has all it needs.

### Consequences

- Good: the engine stays small, and a video does not slow the other workflows.
- Good: FFmpeg and Chromium read files from outside on a machine that has no database.
- Bad: one copy of the worker only, since the work is in its memory. `MEDIA_MAX_CONCURRENT` is the way to do more at a time.
- Bad: the worker has the keys of the object store.
- Bad: a cancelled workflow does not stop the work in the worker, which goes on until it ends or the machine sleeps.
- Bad: an address that anyone can reach can be woken up by anyone, for the minutes until it sleeps again. They get no work
  done without the token.

## Pros and Cons of the Options

### A package worker

- Good: the engine has it already.
- Bad: it has one request for each step. A long one is cut by the time limit of the platform, which is a minute or less on
  many. With an answer sent later, no request reaches the worker while it works, and the platform stops it in the middle.
- Bad: it has no access to the object store, and a video is too large for an answer.

### A worker that takes its steps

- Good: the engine has it already, with leases and retries.
- Bad: a worker that asks for work is awake all day, or something else has to wake it.

### A queue service

- Good: several workers, and no work in memory.
- Bad: one more service, and most platforms do not start a sleeping machine for a message.

## More Information

- Usage: [docs/packages/media.md](../packages/media.md#on-another-machine)
- On Laravel Cloud: [deploy/laravel-cloud](../../deploy/laravel-cloud/README.md#videos-on-a-machine-that-sleeps)
- `internal/packages/functions/media/worker.go`, `remote.go` and `browser.go`, `internal/app/cli/media_worker.go`
