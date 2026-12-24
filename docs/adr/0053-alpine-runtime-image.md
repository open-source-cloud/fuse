# 0053. Alpine for the runtime image

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

[ADR-0045](0045-pdf-and-ocr.md) moved the runtime image to `debian:12-slim`, because Tesseract needs
shared libraries. The next release scan opened 556 alerts, all in Debian packages and none with a
fixed version to install. Which base runs Tesseract without them?

## Decision Drivers

- Known vulnerabilities must have a fix that a new build can install.
- `ocr/tesseract` keeps working, in English and Portuguese and on rotated pages.
- The engine is a static Go binary, so it does not need glibc.

## Considered Options

Trivy results on 2026-12-24, each base with Tesseract and its language data:

- `debian:12-slim`: 556 vulnerabilities.
- `debian:13-slim`: 479 vulnerabilities.
- `alpine:3.25`: 12, all in BusyBox and all with a fixed package. With `apk upgrade`, 0.
- Distroless without Tesseract: local OCR would leave the image.

## Decision Outcome

Chosen option: **`alpine:3.25` with `apk upgrade` in the build**. The release build does not reuse a
cached runtime stage, so each release installs the current packages.

### Consequences

- Good: the scan of the image starts at zero, so a new alert means something.
- Good: the image is smaller.
- Neutral: Tesseract goes from 5.3 to 5.5, so the text of a hard scan can differ a little.
- Bad: images built on top of this one must use `apk` instead of `apt-get`, and a program built for
  glibc does not run in it.
- Bad: each Alpine version gets security fixes for about two years, so the version in the
  Dockerfile must be raised in time.
