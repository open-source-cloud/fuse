# Release notes

[Versions](../VERSIONS.md) explains the numbers and how a release is made.

One file per minor release, named after its tag: `v0.35.0.md`. The CD workflow publishes it on the
[releases page](https://github.com/open-source-cloud/fuse/releases), above the list of commits that it
generates. A release without a file, such as a patch, gets only that list.

The file is written in the release's pull request, so the notes are reviewed with the code. CI fails
when a pull request from `release/vX.Y.Z` has no `docs/releases/vX.Y.Z.md`.

## What to write

Write for someone who runs Fuse and has not followed the pull requests.

1. One or two sentences: what this release is about.
2. **New**: for each feature, what you can do now, who it helps, and a link to its page. No feature
   without a page.
3. **Fixed**: what went wrong before, in the words of the person who saw it.
4. **Before you upgrade**: migrations, changed defaults, workflows that behave differently, new
   permissions. Say "nothing to do" when that is so.
5. **Not tested yet**: what has only run against a fake or an emulator.
6. **Changes**: every pull request with its number, and thanks to the people who contributed.

Say only what was tested. Use full links to files at the tag
(`https://github.com/open-source-cloud/fuse/blob/v0.35.0/docs/...`), because relative links do not work
on the releases page. The rules for [text published here](../CONTRIBUTE.md) apply: plain English, no
em dashes, no emoji, no AI footer.
