# Data

Package id: `fuse/pkg/data`

Shapes the records a workflow moves between nodes: map, filter, join, group, convert. Every
function is deterministic, so the same input always gives the same output, with no model and no
cost per call. Use [`ai/transform`](../AI-DATA.md) when the change needs judgment, such as reading
free text.

All functions run inside the engine. `ai/agent` can use them as tools when its `allowedTools` names
them, for example `fuse/pkg/data/join`.

## Functions

| Function | What it does | Main inputs |
| --- | --- | --- |
| `map` | Computes fields for every item | `items`, `fields` or `expression`, `keep` |
| `filter` | Splits a list by a condition | `items`, `expression` |
| `transform` | Reshapes a whole object or list | `data`, `fields` or `expression` |
| `pick` | Keeps, removes or renames fields | `items`, `fields` or `omit`, `rename` |
| `convert` | Turns text into numbers, dates and booleans | `items`, `fields` |
| `sort` | Sorts by one or more fields | `items`, `by`, `order` |
| `unique` | Removes repeated items | `items`, `by`, `keep` |
| `aggregate` | Counts, sums and averages, by group | `items`, `groupBy`, `values` |
| `explode` | Gives one item per entry of an inner list | `items`, `field`, `as`, `merge`, `prefix` |
| `join` | Matches two lists by key | `left`, `right`, `on`, `type` |
| `pivot` | Turns the values of a field into columns | `items`, `groupBy`, `column`, `field`, `op` |
| `unpivot` | Turns columns into rows | `items`, `fields`, `nameAs`, `valueAs` |
| `window` | Running totals, moving averages, the previous item | `items`, `groupBy`, `values` |
| `fill` | Fills missing values | `items`, `fields`, `method`, `value` |
| `sample` | Takes some items at random | `items`, `size`, `seed` |
| `slice` | Takes a part of the list | `items`, `offset`, `limit` |
| `compare` | Finds what was added, removed or changed | `before`, `after`, `by`, `fields` |
| `concat` | Puts lists one after the other | `first`, `second`, or `lists` |
| `merge` | Combines objects into one | `first`, `second`, or `objects` |
| `validate` | Checks a list or value against a data model | `dataModel`, `items` or `data`, `shape` |
| `model` | Returns the JSON Schema of a data model | `dataModel` |

Functions that return a list put it in `items`, with its size in `count`. So the `rows` of
`sheet/csv-read` or `sql/query` go into `items`, and the result goes into the next function,
`system/foreach` or `sheet/csv-write`. `transform` and `merge` return `result`.

Means, correlations, regressions and other mathematics are in the
[statistics package](stats.md). Matching payments, forecasts, schedules and other answers are in the
[analysis package](analysis.md).

A field can be nested: `address.city`, or `phones.0` for the first entry of a list. A field whose
name really has a dot is found first.

To combine parallel branches at a join node, the node's own merge strategies
([ADR-0012](../adr/0012-join-merge-strategies.md)) may be enough.

## Large sets of rows

A list of items is held in memory and stored with the execution. For more than that, pass a
[file of rows](../adr/0090-rows-passed-between-nodes-as-files.md): map `rowsFile` of `sql/query`,
`sheet/csv-read` or another function here to `rowsFile`, in place of `items`. With `output: file` the
result is a file too, and [`sql/load-rows`](../DATA-TABLES.md#load-rows) saves it to a table.

| Function | What it holds in memory |
| --- | --- |
| `map`, `filter`, `pick`, `convert`, `explode`, `unpivot`, `sample`, `slice`, `concat` | One row |
| `sort` | About 50 MB. The rest waits in temporary files on the disk of the server |
| `aggregate`, `pivot`, `window`, `fill` | One entry per group |
| `join` | The right side. Give the smaller one as `rightFile` |
| `unique` | 16 bytes per different item, for up to 2,000,000 |

`join` takes `leftFile` and `rightFile`, and `concat` a list of `rowsFiles`. A file can go in and values
come out, as when `aggregate` turns millions of rows into 27 states. `rejected` of `filter` and `duplicates`
of `unique` are only counted, not returned. `compare`, `transform`, `merge` and `validate` work on values.

A node that holds groups can take a few hundred megabytes at that limit, about 150,000 groups with two totals.

Such a node may run for 2 hours. When a restart cuts it off, it runs again from the start.

### Coming from pandas

| pandas | Here |
| --- | --- |
| `read_csv` | `sheet/csv-read` with `output: file` |
| `df[df.x > 1]`, `query` | `filter` |
| `assign`, `apply` by row | `map` |
| `astype`, `to_datetime` | `convert` |
| `groupby().agg()` | `aggregate` |
| `merge` | `join` |
| `sort_values`, `drop_duplicates`, `concat` | `sort`, `unique`, `concat` |
| `pivot_table`, `melt` | `pivot`, `unpivot` |
| `rolling`, `shift`, `diff`, `cumsum`, `pct_change` | `window` |
| `fillna`, `ffill` | `fill` |
| `sample`, `head`, `iloc` | `sample`, `slice` |
| `describe`, `corr` | [`stats/describe`, `stats/correlation`](stats.md) |

## Expressions

`map`, `filter` and `transform` take [expr](https://expr-lang.org/docs/language-definition)
expressions, the same language as edge conditions.

- In `map` and `filter` an expression reads `item`, `index` (from 0) and `values`.
- In `transform` it reads `data` and `values`.
- `values` is an optional input with anything else the expression needs, such as a rate or a limit
  that comes from another node. Pass data this way and not by building the text of the expression.

```json
{ "total": "round(item.price * item.quantity * 100) / 100", "city": "item.address?.city ?? \"unknown\"" }
```

`map` keeps the other fields of each item unless `keep` is false.

An expression cannot reach files, the network, environment variables or the engine. It is also
limited in time and size, see [Limits](#limits).

## When an item fails

`map`, `filter`, `convert` and `validate` stop at the first item that fails, and the error names it
(`item 3: ...`, counting from 0). With `"onError": "skip"` the item is left out and listed in
`errors` (the first 100) and `errorCount`, so good rows go on and bad ones can be reported.

## convert

CSV and form data arrive as text. `convert` reads it, and fails when the text does not fit instead
of guessing:

```json
[
  { "field": "total", "type": "number", "decimal": "," },
  { "field": "issued", "type": "date", "format": "DD/MM/YYYY" },
  { "field": "active", "type": "bool", "default": false }
]
```

- `type`: `string`, `int`, `number`, `bool`, `date` (`2026-12-23`) or `datetime` (RFC 3339).
- `decimal`: `.` (default) or `,`. With `,`, `R$ 1.234,56` is 1234.56, and `1.50` is an error since
  it is not written that way.
- `format`: how the date is written, with `YYYY`, `YY`, `MM`, `M`, `DD`, `D`, `HH`, `mm`, `ss`, `SSS`
  and `Z`. Without it, ISO dates are read.
- `timezone`: the zone of a date that has none, such as `America/Sao_Paulo`. Default UTC.
- `default`: used when the value is missing, null or empty. Without it an empty value becomes null.

## aggregate

```json
{
  "groupBy": ["customer"],
  "values": [
    { "op": "sum", "field": "total", "as": "total" },
    { "op": "count", "as": "orders" }
  ]
}
```

`op` is `count`, `countDistinct`, `sum`, `avg`, `min`, `max`, `first`, `last` or `list`. Null and
missing values are left out, as in SQL. `sum` and `avg` add decimals exactly, so 0.1 + 0.2 is 0.3.
They fail on text: convert it first. Without `groupBy` there is one group with everything.

## pivot and unpivot

`pivot` gives one item per group and one column per value of `column`. `op` is any of `aggregate`, `sum` by
default. A cell without items is null.

```json
{ "groupBy": ["city"], "column": "month", "field": "total", "op": "sum" }
```

The new columns are in `columns`, up to 1,000. `unpivot` does the opposite: each field in `fields` becomes an
item with its name and its value.

## window

Adds a field computed from the items before, in the order they come, so use `sort` first. Each group in
`groupBy` starts again.

```json
{
  "groupBy": ["store"],
  "values": [
    { "op": "movingAvg", "field": "total", "size": 7, "as": "weekAverage" },
    { "op": "percentChange", "field": "total", "as": "growth" }
  ]
}
```

| `op` | Result |
| --- | --- |
| `rowNumber` | 1, 2, 3 and so on |
| `previous` | The value `size` items back, 1 by default |
| `change`, `percentChange` | The difference to it, in value or in percent |
| `cumulativeSum` | The sum up to this item |
| `movingSum`, `movingAvg`, `movingMin`, `movingMax` | Over the last `size` items, with this one. Null until there are that many |

Null values are left out of sums and averages.

## fill

`method` is `value` (writes `value`), `previous` (repeats the last value before it) or `mean` (the average of
the field). `previous` and `mean` can work by group. Missing, null and empty text are filled.

## sample and slice

`sample` takes `size` items, each with the same chance, in their order. The same `seed` always takes the
same ones, so a run can be repeated. `slice` leaves out `offset` items and returns the next `limit`.

## join

`type` is `inner` (default), `left`, `right`, `full` or `anti` (left items without a match). Fields
of the right list whose name also exists on the left get `rightPrefix` (default `right_`).

The text `"1"` and the number `1` do not match, which often happens when one list comes from a CSV
and the other from a database. The outputs `matched`, `leftOnly` and `rightOnly` show it. Use
`convert` on one side first. A null key matches nothing.

## compare

Useful to sync two systems: compare the list from yesterday with the one from today, then insert
`added`, update `changed` and delete `removed`. Every item needs its own value in `by`.

## validate

Checks data against a saved [data model](../DATA-MODELS.md), named as `customer` (the latest version)
or `customer@2`. Give `items` to check each entry of a list, or `data` for one value, which comes back
in `result`.

Types must match exactly: the text `"1"` is not a number. For flat rows, such as those of a CSV, set
`shape` to true. Text is then read as the type of its field and `address.city` goes into `address`,
[as with SQL rows](../DATA-MODELS.md#map-rows-to-objects). Use `convert` first when numbers have a
decimal comma or dates are written like `31/12/2026`.

## model

Returns `schema`, `name` and `version` of a data model. Map `schema` to the `jsonSchema` input of
`ai/extract` to make a model's answer fit it. A `$ref` to another data model is not replaced.

## Limits

| Limit | Value |
| --- | --- |
| Time per node | 30 seconds, or 2 hours with a file of rows |
| Values in an input or in the output (objects, lists and cells all count) | 2,000,000 |
| Text in an input or in the output | 64 MiB |
| What `aggregate`, `join` and the others hold of a file | The same 2,000,000 values and 64 MiB |
| Nesting | 100 levels |
| Length of an expression | 10,000 characters, 500 syntax nodes |
| Expressions in `fields` | 200 |

A node past a limit fails, also with `onError` set to skip. The time is checked on every item and
on every pass of a loop inside an expression.

Secrets cannot be used as data, since results are stored.

## Examples

[`examples/workflows/data-sales-report-example.json`](../../examples/workflows/data-sales-report-example.json)
reads sales from a CSV in Brazilian format and returns the total per customer, largest first.

[`examples/workflows/data-frame-example.json`](../../examples/workflows/data-frame-example.json) passes the
rows as files: it reads a CSV, adds a moving average per store and fits a line that predicts the sales.
