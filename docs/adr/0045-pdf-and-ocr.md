# 0045. PDF in a WebAssembly sandbox, OCR by command line and API

- Status: Accepted
- Date: 2026-12-23
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Workflows need to read PDFs, digital and scanned. The files come from users and from websites, and
PDF parsers have a long history of memory bugs. The engine is a static Go binary (`CGO_ENABLED=0`)
that runs in a container image and also on platforms that build it from source and offer no system
packages, such as Laravel Cloud. The project is Apache-2.0, so what it links and ships must allow
that.

## Decision Drivers

- A hostile file must not read the engine's memory, stop the engine or use all of its memory or CPU.
- PDF functions should work wherever the engine runs.
- No AGPL or GPL code in the binary or the image as part of the product.
- Good reading order for documents in columns, and tables, without a paid service.

## Considered Options

- MuPDF, through its Go bindings or `mutool`.
- Poppler (`pdftotext`, `pdftoppm`) as a program in the image.
- Pure Go parsers.
- PDFium compiled to WebAssembly, run by wazero inside the engine.
- For OCR: Tesseract through cgo, Tesseract as a program, Tesseract compiled to WebAssembly, or a
  hosted API.

## Decision Outcome

**PDFium in WebAssembly** for everything that touches a PDF. Each file gets a new instance with a
memory limit, no file system, no network and a deadline that stops it at any instruction. It is
Apache-2.0 (the bindings are MIT), needs no cgo and no system package.

The Markdown writer is our own code (`internal/pdf/layout.go`, `markdown.go`) on top of the
positions and fonts PDFium returns. The Go converters we tried on the same engine write tables as
plain lines, mount the server's whole file system in the sandbox and set no limits.

**Tesseract as a program** for local OCR. It receives pixels the engine has already decoded, on
stdin, with a fixed argument list and a clean environment. **Datalab** is the hosted option, and the
only one on servers without the program.

The image changes from distroless static to `debian:12-slim` (`alpine:3.25` since
[ADR-0053](0053-alpine-runtime-image.md)), because Tesseract needs shared
libraries and language data.

### Consequences

- Good: a damaged or hostile PDF fails its own node. This is tested with a memory limit and a
  deadline.
- Good: `fuse/pkg/pdf` behaves the same in every deployment.
- Bad: PDFium in WebAssembly is about half as fast as native, and compiling it takes a few seconds
  on the first file.
- Bad: the image is larger and has more packages to keep patched. It also has a shell now.
- Bad: `ocr/tesseract` depends on where the engine runs.
- Neutral: the Markdown is a best effort based on geometry. Hard layouts need Datalab.

## Pros and Cons of the Options

- **MuPDF**: the best text extraction, but AGPL or a paid license.
- **Poppler**: mature, but GPL, needs a system package, and runs a C++ parser outside a sandbox.
- **Pure Go parsers**: simple to ship, but they fail on many real files and cannot draw pages, which
  OCR needs.
- **Tesseract through cgo**: ends the static binary, and a crash would stop the engine.
- **Tesseract in WebAssembly**: would work everywhere, but the Go package for it has had no release
  since 2023. Worth another look if that changes.

## More Information

Code: `internal/pdf`, `internal/packages/functions/pdf`, `internal/packages/functions/ocr`. Guides:
[PDF](../packages/pdf.md), [OCR](../packages/ocr.md). Related:
[ADR-0019](0019-object-store-payload-externalization.md) (files by key),
[ADR-0021](0021-deployment-and-delivery-architecture.md) (image).
