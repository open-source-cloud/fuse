# Analysis package (`fuse/pkg/analysis`)

Each function answers one question about a business in one step.

| Function | The question | Main inputs |
| --- | --- | --- |
| `reconcile` | Which record matches which, even with another date or amount? | `left`, `right`, `amount`, `date`, `key`, `text` |
| `anomalies` | What is out of the ordinary, and why? | `fields`, `groupBy`, `scale`, `since` |
| `forecast` | How much comes next, and how wrong can that be? | `date`, `field`, `every`, `periods` |
| `abc-curve` | Which few make almost all of the result? | `groupBy`, `field` |
| `segments` | Which customers buy the most, and which are disappearing? | `customer`, `date`, `amount` |
| `scenarios` | What happens if sales fall or a tax changes? | `values`, `scenarios`, `formulas` |
| `schedule` | In which order, and on which machine, should the jobs run? | `start`, `machines`, `duration`, `due` |
| `choose` | What is the best use of a budget? | `value`, `limits` |
| `ab-test` | Did the change work, or was it luck? | `variant`, `result` |

The same input always gives the same answer: no model is called. To explain a result in words, pass it to
an AI node afterwards, and take the numbers from here.

All read `rowsFile` (`leftFile` and `rightFile` in `reconcile`) for
[large sets of rows](data.md#large-sets-of-rows). `reconcile`, `anomalies`, `abc-curve` and `segments` can
also write a file. Text
has to become numbers and dates with [`data/convert`](data.md#convert) first. A date is read as it is
written: a time zone does not move it to another day.

[`analysis-example.json`](../../examples/workflows/analysis-example.json) uses the first three, and
[`decisions-example.json`](../../examples/workflows/decisions-example.json) the others.

## reconcile

```json
{
  "amount": { "left": "total", "right": "amount" },
  "date": "day",
  "text": { "left": "customer", "right": "memo" },
  "days": 3,
  "tolerancePercent": 3
}
```

`items` has every record once:

| `status` | Meaning |
| --- | --- |
| `matched` | A pair, and no other record fits either of the two as well |
| `review` | A pair that a person should look at. `reason` says why |
| `leftOnly`, `rightOnly` | No pair |

| `reason` | Meaning |
| --- | --- |
| `alternatives` | Another record fits as well. The pair shown is the closest one |
| `amount`, `date` | The key is the same, but the amount or the date is further apart than allowed |
| `missingValue` | A record has no amount or no date |

How it decides:

1. With `key`, records with the same key are a pair, whatever the amount. Two different keys never are. A
   record without a key can still match by amount.
2. By amount, both must be within `tolerance` or `tolerancePercent`, and within `days`.
3. An equal amount and words in common, from `text`, come first. The closer amount and date come next.
4. A closer date alone does not make a pair sure, because banks take a day or two. With `days: 0`, only the
   same date matches.

A `matched` pair is the only one that fits, which is not proof. When a payment is missing, a stranger with
the same amount can take its place, and a wide tolerance makes that more likely. In a test with 5,000
payments of random amounts over 300 days, one in ten without a pair, all 4,000 pairs with equal amounts were
found. With a fee of 1% and a tolerance of 1.01%, 1,330 were `matched`, 13 of them wrong, and 2,146 went to
`review`. A `key` or a `text` helps more than a wider tolerance.

`totals` explains the difference between the two sides: `rightOnly` minus `leftOnly` plus `pairDifference`
is `difference`. A record matches one other record: one deposit for several sales is not found yet.

## anomalies

```json
{ "fields": ["total", "taxRate"], "groupBy": "supplier" }
```

`items` has only the unusual items, each with a field `anomalies`: a list with `field`, `value`, `typical`,
`low`, `high`, `direction`, `changePercent`, `score`, `history` and a `reason` in words.

A value is unusual when its distance from the median of its group is more than `limit` times the usual
distance (the median absolute deviation). Unlike a mean, this does not move with the values we look for.
When most values are the same, such as a tax rate, any other one stands out. `score` is null when the values
never changed before.

- `scale: ratio` suits spending and prices, where a few large amounts are normal. It looks at how many times
  larger a value is, and needs values above 0.
- `minChange: 5` leaves out what is within 5% of the typical value.
- `date` and `since` check only items from that day on against the earlier ones, for a workflow that runs
  every day.
- A group with fewer than `minHistory` values is not judged. `notJudged` counts its values and `smallGroups`
  names it, so an empty list of anomalies does not hide it.

To see the worst first, sort by `anomalies.0.score`.

[`stats/outliers`](stats.md) is the simpler version, with one field and no groups.

## forecast

```json
{ "date": "day", "field": "total", "every": "month", "periods": 3 }
```

It adds up the items of each period and returns `items` with `date` (the first day), `value`, `low` and
`high`. The real number should fall between `low` and `high` in 80 of 100 cases, or what `level` says.

**A short history is not turned into a confident number.** Look at `enough` and `confidence`:

| `confidence` | When |
| --- | --- |
| `none` | Fewer than 6 periods, or fewer than twice the periods asked for. There are no numbers, and `enough` is false |
| `low` | Less than two seasons (24 months, 104 weeks or 14 days), a typical error above 50%, or worse than repeating an earlier number |
| `normal` | None of these |

`series` says more: the `method`, the `typicalErrorPercent`, which comes from making the forecast again at
earlier moments, and `warnings`. `simpleErrorPercent` is the error of repeating the last number, or the one
of the same season, for comparison.

- **An unfinished last period is left out.** On December 10, December would look like a bad month. It is
  noticed when its items stop earlier than in every other period. Set `until` to the last day with complete
  data to decide it yourself.
- With `sum` and `count`, a period without items is 0. With `avg` and `last`, it repeats the one before.
- `groupBy` makes one forecast per product or store, up to 1,000. A series that stopped has zeros since then.
  Pass many series as `rowsFile`, which has a longer time limit.

It uses exponential smoothing: a level, with a fading trend and a season when they help. It knows only the
past of this one number. It does not know about holidays that move, prices or a new customer. A season of a
year is not looked for in daily data, only the days of the week.

## abc-curve

```json
{ "groupBy": "product", "field": "total" }
```

`items` has each product with `rank`, `total`, `sharePercent`, `cumulativePercent` and `class`, the largest
first. Class A is the few that make 80% of the total (`a`), B goes on to 95% (`b`), and C is the rest. The
one that crosses a limit still belongs to the class. A total of 0 or below is always C. `classes` sums them up.

## segments

```json
{ "customer": "customerId", "date": "day", "amount": "total" }
```

Each customer gets two labels. `value` is A, B or C, as in the ABC curve. `activity` compares the time since
the last purchase with how often this customer buys:

| `activity` | When |
| --- | --- |
| `new` | One or two visits, the first one not long ago |
| `active` | Within the usual time |
| `slowing` | Over 2 times the usual time (`slowingAfter`) |
| `lost` | Over 4 times the usual time (`lostAfter`) |
| `unknown` | Nobody has bought twice, so there is no usual time |

A customer who buys once a year is not late after three months. With few visits, the usual time leans on that
of the other customers. The ones to call first have value A and are `slowing`. `segments` counts each group.

Set `until` to today in a workflow that runs often. The default is the last date in the items.

## scenarios

```json
{
  "values": { "volume": 1, "taxRate": 0.18 },
  "scenarios": [
    { "name": "sales fall", "changePercent": { "volume": -20 } },
    { "name": "new tax", "values": { "taxRate": 0.27 } }
  ],
  "formulas": [
    { "as": "revenue", "expression": "item.units * item.price * values.volume" },
    { "as": "tax", "expression": "result.revenue * values.taxRate" }
  ],
  "ratios": { "taxShare": "result.tax / result.revenue" }
}
```

The formulas run for every item and are added up, once for today (`base`) and once per scenario. Each entry of
`items` has `results`, `difference` and `differencePercent` from the base. `ratios` are computed from the sums,
since a margin cannot be added up. Without `items`, the formulas read only `values`.

The function computes what the formulas say. It does not know that customers buy less when a price rises: put
that in the scenario.

## schedule

```json
{
  "start": "2026-12-28T08:00:00-03:00",
  "machines": ["Printer 1", { "name": "Printer 2", "from": "2026-12-28T14:00:00" }],
  "duration": "hours",
  "due": "deliverBy",
  "setupBy": "color",
  "setup": 0.25
}
```

Each job comes back with `plan`: `machine`, `position`, `start`, `end` and `lateHours`. The plan has the fewest
late hours it can find, counted `priority` times, and then ends as early as it can. `inOrder` is the result of
the order given, to compare.

It tries many plans, and does not prove that the one it returns is the best. In a test with 60 small queues, 54
plans were the best one, and all together had 1% more late hours than the best.

Machines run day and night without a break, and a job is not split. Give a machine that stops at night its real
free time with `from`, and plan one day at a time.

## choose

```json
{ "value": "profit", "limits": { "cost": 10000, "hours": 40 } }
```

`items` has the ones to choose, whole, that are worth the most within every limit, and `rejected` the others.
`exact` says whether no other choice is better. When the search is cut short, `bestPossible` is a number that no
choice can pass. For amounts that can be split, use [`stats/optimize`](stats.md#optimize).

## ab-test

```json
{ "variant": "page", "result": "bought" }
```

One item per person, with `result` true or false, or a number such as the amount spent. With totals, give one
item per variant and set `visitors` and `conversions`.

| `verdict` | Meaning |
| --- | --- |
| `better`, `worse` | A real difference, as sure as `level` (95%) |
| `noRelevantDifference` | Any difference is smaller than `minChange` (10% of the control) |
| `notEnough` | It could still be luck. `neededPerVariant` is about how many people it takes to see a change of `minChange` |

- Decide the number of people before the test, and read the result once, at the end. Reading every day until it
  says `better` finds winners that are not there.
- With several variants, each comparison has to be surer, and the function does that.
- `warnings` has `unevenSplit` when one variant got more people than chance explains. That usually means a
  mistake in how they were assigned.

It uses a z-test with Newcombe's interval for conversions, and Welch's test for numbers.

## Limits

| Limit | Value |
| --- | --- |
| Records held by `reconcile` | 2,000,000 values and 64 MiB of text, both sides together, when they come as files |
| Possible pairs of `reconcile` | 5,000,000 |
| Numbers held by `anomalies` | 10,000,000 |
| Periods of history used by `forecast` | The last 1,000 |
| Scenarios | 50 |
| `schedule` | 500 jobs and 50 machines |
| `choose` | 2,000 items and 20 limits |
| Variants of `ab-test` | 20 |

The [limits of the data package](data.md#limits) also apply.
