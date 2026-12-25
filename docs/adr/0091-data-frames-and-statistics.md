# 0091. Data frame steps and statistics over files of rows

- Status: Proposed
- Date: 2026-12-25
- Deciders: FUSE maintainers

## Context and Problem Statement

[ADR-0090](0090-rows-passed-between-nodes-as-files.md) lets millions of rows go from a source to a table.
Between the two, `fuse/pkg/data` still works on lists held in memory, up to 2,000,000 values. People who
prepare data with pandas also expect pivots, moving averages, filling of gaps, summaries, correlations and
regressions. How should FUSE offer them, for small lists and for large files alike?

## Decision Drivers

- Memory does not grow with the rows, or the node says so and stops.
- One set of functions to learn, whatever the size of the data.
- Results that match the tools people compare with.
- A single binary built without C.
- Libraries that are maintained.

## Considered Options

For tables:

- **Extend `fuse/pkg/data` to read and write files of rows**, one row at a time
- **dataframe-go** (`rocketlaunchr/dataframe-go`) or **Gota** (`go-gota/gota`)
- **DuckDB** in a separate worker

For mathematics: **Gonum**, or formulas of our own.

## Decision Outcome

### Tables

The functions of `fuse/pkg/data` that work on items also take `rowsFile`, and `output: file` writes one. The
answer is the same as with values. New functions: `pivot`, `unpivot`, `window`, `fill`, `sample` and `slice`.

- Functions that look at one row hold one row.
- `sort` sorts parts of about 48 MiB, writes them to temporary files and merges them.
- `aggregate`, `pivot`, `window` and `fill` hold their groups, and `join` its right side. What they hold
  counts against the limit of a list, 2,000,000 values and 64 MiB of text, and the node fails past it.
- `unique` holds a hash of 16 bytes per different item, up to 2,000,000.

With a file, a node works outside the workflow's worker, for up to 2 hours. If a restart cuts it off it runs
again from the start, which is safe: it only writes its own file, complete or not at all.

### Statistics

A new package, `fuse/pkg/stats`, on Gonum: `describe`, `histogram`, `correlation`, `regression`, `predict`,
`t-test`, `outliers`, `matrix` and `optimize`. Quantiles are our own, because pandas and spreadsheets use a
kind that Gonum does not have. A regression adds up products as the rows arrive, so it needs the same memory
for any number of them. The others hold up to 10,000,000 numbers.

### Agents

These functions are tools only when `allowedTools` names them, and a model cannot use files with them, as in
ADR-0090.

### Consequences

- Good: cleaning, grouping and joining large files needs no database and no other service.
- Good: a workflow moves from small to large data by changing two inputs.
- Bad: rows are read as JSON, one at a time and on one CPU. An engine that works by column is many times
  faster. DuckDB in a separate worker is still the plan for questions over large files.
- Bad: the nodes that hold groups or numbers can take a few hundred megabytes each, so a small replica should
  not run several of them at once.
- Bad: grouping by a field with millions of different values does not fit. It has to be done in a database.
- Bad: `sort` needs free space on the disk of the replica, about the size of the compressed file.
- Bad: training models other than a line stays outside FUSE.

## Measurements

One 4 CPU container, files on its disk, 10,000,000 rows of 6 fields (184 MB compressed), two nodes at a time.
Each one ran alone in its own process, without the rest of the engine, which adds about 113 MB. They are not
production speeds.

| Node | Time | Peak memory |
| --- | --- | --- |
| Reading the file, with `slice` | 23 s | 19 MB |
| `filter`, half of the rows to a file | 91 s | 28 MB |
| `map`, one new field, to a file | 107 s | 26 MB |
| `aggregate` into 300 groups | 37 s | 19 MB |
| `aggregate` into 100,000 groups, two totals | 54 s | 200 MB |
| `pivot`, 300 rows and 12 columns | 47 s | 20 MB |
| `sort` by two fields, to a file | 165 s | 146 MB |
| `window`, two fields in 100,000 groups, to a file | 189 s | 169 MB |
| `join` with 100,000 rows of 6 fields, to a file | 147 s | 132 MB |
| `unique`, 1,199,685 different items, to a file | 40 s | 133 MB |
| `describe`, one field | 24 s | 176 MB |
| `regression`, two features | 28 s | 21 MB |
| `correlation`, two fields of 5,000,000 rows | 12 s | 177 MB |

Reading was 2.4 times slower (56 s) before the reader of files of rows was rewritten for this change.

Pivot, aggregate, window, fill, sort, join, describe, correlation, regression, t-test and histogram were
compared with pandas, SciPy and statsmodels on 3,000 random rows, with values and with files, and 150 random
plans of `optimize` with SciPy. All agreed.

Not measured: a store with network delay, and rows with long text.

## Pros and Cons of the Options

### dataframe-go or Gota

- Good: an API close to pandas.
- Bad: both hold everything in memory. 1,000,000 rows of 4 columns (38 MB of CSV) took dataframe-go to a peak
  of 268 MB.
- Bad: dataframe-go has no grouping and no join, which are the reason to use a data frame.
- Bad: no change since October 2021, in either.

### DuckDB

- Good: the fastest by far, and SQL is widely known.
- Bad: it needs C, so it cannot be in the engine's binary. It waits for its own worker.

### Gonum

- Good: maintained (release 0.18.0 in November 2026), written in Go and split in packages, so only what is
  used enters the binary.
- Bad: its API is not declared stable, so an update can need changes here.
- Bad: its linear program solver has no whole numbers and cannot be stopped, so `optimize` is limited to 100
  variables and 100 constraints.

## More Information

- Code: `internal/packages/functions/data`. Docs: [`data.md`](../packages/data.md) and
  [`stats.md`](../packages/stats.md).
- Related: [ADR-0050](0050-deterministic-data-package.md).
