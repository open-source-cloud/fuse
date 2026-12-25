# Versions

Fuse is in beta. Every version before 1.0 is a beta version, also when nothing in its name says so. You
can install it, test it and run real work on it, but some things still change from one version to the
next. This page says what the numbers mean, what can change, how a version is made and what leads to 1.0.

## What the numbers mean

A version has three numbers, such as `v0.35.1`.

| Number | Goes up when | Example |
| --- | --- | --- |
| First | Fuse leaves beta. It stays 0 until then | `v1.0.0` |
| Second | A new version comes out, with features or with a change that you have to prepare for | `v0.35.0` to `v0.36.0` |
| Third | Something is fixed. We call it a patch | `v0.35.0` to `v0.35.1` |

The second number has no limit. After `v0.38.0` comes `v0.39.0`, and it goes on, up to `v0.99.0` or
further if it takes that long. No number leads to 1.0 by itself: see [What leads to 1.0](#what-leads-to-10).

Two other things have versions of their own:

- `/v1` in the address of the [HTTP API](API.md) is the version of the API. It does not mean Fuse 1.0.
- Each workflow that you save gets a version number too. It counts your changes, not ours.

## What beta means for you

Between two versions such as `v0.37.0` and `v0.38.0`, these can change:

- the fields and answers of the HTTP API, and the JSON of a workflow;
- the settings and their defaults;
- the commands of `fuse` and the Go SDK;
- what a function accepts and returns.

We change them only for a reason, and the [release notes](https://github.com/open-source-cloud/fuse/releases)
say it under "Before you upgrade". A patch only has fixes, and its
release lists them.

Fixes go into the newest version. Older ones do not get patches, so an update is how you
receive a fix, also [a security fix](SECURITY.md#supported-versions).

"Not tested yet" in the release notes lists what has not run against a real service. Read it before you
depend on one of those parts.

## Upgrade

1. Use a fixed version in production, such as `uranustechnologies/fuse:0.35.1`. The tag `latest` moves with
   every release.
2. Read "Before you upgrade" of every version between yours and the new one.
3. Back up the database.
4. Try the new version with a copy of your workflows. [`fuse workflow validate`](CLI.md) checks the files.
5. Go through each second number in order: `v0.36.0`, then `v0.37.0`, then `v0.38.0`. A version is
   made to work next to the one before it, not next to older ones. This matters most when you have several
   replicas or may want to go back.

The migrations of the database run on the first start, or before it with `fuse migrate`.

## Go back

From `v0.36.0` on, you can start the version before again on the same database. What only the newer
version does stops working. Going back more than one version, or to `v0.35.1` and older, needs the backup or a
few steps by hand: see [Go back to the version before](DEPLOYMENT.md#go-back-to-the-version-before).

A version can have an exception. Its release notes say so.

## How we choose what goes in a version

- **A version has a theme.** The first sentence of its release notes says it. `v0.38.0`, for example, is
  about speed and changes nothing in how you write workflows.
- **The theme comes from the [roadmap](ROADMAP.md) and from real use.** What running Fuse in production
  shows comes before new ideas.
- **What does not fit waits.** A good idea with another theme goes to a later version.
- **When the scope is done, the version closes.** After that it only receives fixes, tests and documentation.
- **A version comes out when it is ready**, not on a date.

To propose something, open an [issue](https://github.com/open-source-cloud/fuse/issues) and say what you
want to do with it.

## How a version is made

This part is for people who work on Fuse.

1. The version gets a branch, such as `release/v0.38.0`. When the version before is not out yet, the
   branch starts from that one.
2. Each change is a pull request to that branch, not to `main`.
3. One pull request takes the branch to `main`. It has the [release notes](releases/README.md), and CI
   fails without them.
4. After the merge, CI and the end-to-end tests run on `main`. When they pass, the
   [CD workflow](../.github/workflows/cd.yml) creates the tag, the release, the Docker image, the Helm chart
   and the programs for macOS and Linux.
5. [docs.uranus.com.br](https://docs.uranus.com.br/fuse/) goes out with the version. Prepare its pages while
   the pull request is open, and publish them as soon as the tag exists. They say what came out, what works
   and what is not tested yet. A version is not finished while the site describes the one before.

A fix that cannot wait goes to `main` in its own pull request and comes out as a patch. Merge it into the
open release branches too.

The CD workflow does not read the name of the branch. It looks at the first line of each commit that
reached `main` since the last tag:

| Commit | Next version after `v0.35.1` |
| --- | --- |
| `feat: ...` | `v0.36.0` |
| Any type with `!`, such as `fix!: ...`, or `BREAKING CHANGE` in the message | `v0.36.0` |
| `fix: ...` | `v0.35.2` |
| Only `perf:`, `docs:`, `chore:`, `refactor:`, `test:` or `build:` | None |

So, when you merge:

- Squash the pull request of a version with the title `feat: vX.Y.Z`, also when it only has fixes or
  makes things faster. With `perf: vX.Y.Z` nothing comes out.
- Do not merge another `feat:` to `main`. It would take the number of the version that is being prepared.
- Wait for the tag of one version before you merge the next. Two merged together come out as one.

## What leads to 1.0

`v1.0.0` comes when the first three phases of the [roadmap](ROADMAP.md) are done, not on a date or at a
certain number. In short:

1. Fuse runs for 14 days in a test environment without a stuck execution.
2. A real business process runs in production for 30 days without a lost execution.
3. There is a written compatibility policy for the `/v1` API and for workflows, and someone outside the
   project runs Fuse with only the documentation.

From 1.0 on, that policy replaces "What beta means for you", and a change that breaks what you have raises
the first number.

The CD workflow never leaves 0 by itself. To release 1.0, remove `allow-initial-development-versions` from
it in the pull request of that version. The next release is then `v1.0.0`.
