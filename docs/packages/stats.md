# Statistics package (`fuse/pkg/stats`)

Summaries, tests and small models over the records of a workflow, with [Gonum](https://www.gonum.org/).
Every function is deterministic and runs inside the engine.

| Function | What it does | Main inputs |
| --- | --- | --- |
| `describe` | Count, mean, deviation, quartiles, smallest and largest of each field | `fields` |
| `histogram` | Counts the values in ranges of the same width | `field`, `bins` |
| `correlation` | Which fields change together | `fields`, `method` |
| `regression` | Fits a line that explains one field with others | `target`, `features` |
| `predict` | Uses that line on other items | `model`, `as` |
| `t-test` | Whether two groups really differ | `field`, `groupBy` |
| `outliers` | Returns the items far from the others | `field`, `method`, `factor` |
| `matrix` | Multiplies, transposes, inverts and solves | `op`, `a`, `b` |
| `optimize` | Finds the best plan within limits | `objective`, `constraints`, `bounds` |

All but `matrix` and `optimize` read `items`, or `rowsFile` for
[large sets of rows](data.md#large-sets-of-rows). `predict` and `outliers` can also write a file.

A missing, null or empty value is not a number: it is left out and counted in `missing` or `skipped`.
Other text fails, so [`data/convert`](data.md#convert) comes first after a CSV. A figure that does not
exist, such as the deviation of one number, is null.

## describe

`std` divides by the count minus one. `p25`, `median`, `p75` and `p95` draw a straight line between the
two closest values. Both are what pandas and spreadsheets do.

## regression and predict

```json
{ "target": "price", "features": ["area", "rooms"] }
```

The outputs are `model`, `r2`, `adjustedR2`, `residualStd` and, for each feature, `coefficient`,
`stdError`, `tValue` and `pValue`. Map `model` to `predict` to add `predicted_price` to other items. An
item without one of the features gets null.

The fit reads the rows once and holds only their sums, so it works on a file of any size. It fails when a
feature never changes or can be computed from the others.

It is a line. It says nothing about causes, and little about values outside those it was fitted on.

## t-test

Welch's test. `groupBy` is a field with two values, such as `before` and `after`. `difference` is the
second group minus the first, and `groups` says which is which.

## optimize

Linear programming: each unit of a variable is worth a fixed amount, and takes a fixed amount of each limit.

```json
{
  "goal": "maximize",
  "objective": { "tables": 40, "chairs": 25 },
  "constraints": [
    { "name": "wood", "terms": { "tables": 3, "chairs": 1 }, "op": "<=", "value": 120 },
    { "name": "hours", "terms": { "tables": 2, "chairs": 2 }, "op": "<=", "value": 100 }
  ],
  "bounds": { "chairs": { "max": 40 } }
}
```

`values` has the best amount of each variable, `total` what the plan is worth, and `constraints` how much
of each limit is `used` and left (`slack`). Variables start at 0 unless `bounds` gives another `min`. They
can come out with decimals: there is no option for whole numbers only.

## Limits

| Limit | Value |
| --- | --- |
| Numbers held at once by `describe`, `histogram`, `correlation` and `outliers` | 10,000,000 |
| Fields in one call | 100 |
| Rows and columns of a matrix | 500 |
| Variables, and constraints, of `optimize` | 100 of each, where a `max` counts as a constraint |

Past the first one, use fewer fields or [`data/sample`](data.md#sample-and-slice). The
[limits of the data package](data.md#limits) also apply.
