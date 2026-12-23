# 0046. Documents from Markdown, with our own Word and PowerPoint writers

- Status: Accepted
- Date: 2026-12-23
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Workflows need to make PDF, Word and PowerPoint files. The content comes from data, from people who
write templates and from language models. The engine is a static Go binary that also runs on
platforms without system packages, and the project is Apache-2.0.

## Decision Drivers

- One way to describe a document for every format, that people and models already know.
- Nothing to install, and no license that conflicts with Apache-2.0.
- Values and templates that are not trusted must not change the document's structure, read other
  things or use the engine's memory without limit.

## Considered Options

- HTML printed by Chromium for PDF, and LibreOffice to convert to the others.
- UniOffice for Word and PowerPoint.
- Smaller Go libraries for Word and PowerPoint.
- Markdown, with a PDF library and our own Word and PowerPoint writers.

## Decision Outcome

**Markdown filled by `text/template`**, parsed once by goldmark (MIT) into blocks. PDF uses fpdf
(MIT) for the file and our own layout, with the Go fonts (BSD) built in. Word and PowerPoint files
are zip files of XML, and the few parts these documents need are written with the standard library.

The template is changed after it is parsed: each value is escaped, each turn of a range is counted,
and the functions that could grow memory are removed. Pictures only come from the object store.

### Consequences

- Good: works in every deployment, takes milliseconds, and adds three small libraries.
- Good: the same text makes the three formats.
- Bad: the look is fixed. There are no brand colors or fonts, and an existing Word or PowerPoint file
  cannot be used as the template yet.
- Bad: we maintain the two writers. Tests check that the XML is well formed and that every link
  between parts exists, but not how each program shows it.
- Bad: PDFs have no Asian scripts or emoji.

## Pros and Cons of the Options

- **Chromium and LibreOffice**: the best control of the look, but hundreds of megabytes of
  programs that are not on every server, and HTML can make requests to the internal network.
- **UniOffice**: the most complete, but needs a paid license.
- **Smaller Go libraries**: most are new or have one author, and would be a larger risk than the few
  hundred lines they save.

## More Information

Code: `internal/document`, `internal/packages/functions/document`. Guide:
[document package](../packages/document.md).
