# 0092. Functions that answer business questions

- Status: Proposed
- Date: 2026-12-25
- Deciders: FUSE maintainers

## Context and Problem Statement

[ADR-0091](0091-data-frames-and-statistics.md) added statistics such as `regression` and `outliers`. To
match sales with a bank statement or forecast revenue, an author must still know which ones to combine, and
how to read them. How should FUSE answer these questions in one step?

## Decision Drivers

- The input and the output are in the words of the business, not of statistics.
- The same input gives the same answer, since people act on these numbers and audit them.
- An answer that is not reliable says so.
- A single binary built without C.

## Considered Options

- **A package of deterministic functions**, on Gonum
- **Workflows made of the existing functions**, as examples to copy
- **Ask an AI model** to match, judge and forecast
- **A Python worker** with statsmodels or Prophet
- **foresight-go** (`milkway/foresight-go`) for the forecast alone

## Decision Outcome

Chosen: a package of deterministic functions, `fuse/pkg/analysis`, with `reconcile`, `anomalies` and
`forecast`. AI can explain a result in a later node. It does not produce the numbers.

Each function says what it does not know, in its output and not in an error, so a workflow can branch on it:

- `reconcile` calls a pair `matched` only when no other record fits as well. Otherwise it is `review`.
- `anomalies` lists the groups that are too small to judge.
- `forecast` returns no number for a short history, and `confidence` for the rest.

### How they work

- `reconcile` takes the best pairs first, and the most pairs among equally good ones. It does not look for
  the largest number of pairs overall, because that breaks a perfect pair to make two doubtful ones.
- `anomalies` compares with the median and the median absolute deviation of the group.
- `forecast` fits four kinds of exponential smoothing with additive errors (level, fading trend, season, both)
  and takes the one with the lowest AICc. The margin uses the larger of the error of the fit and the error
  of forecasts made again at up to 8 earlier moments.

The code is in the package of the data functions, like `fuse/pkg/stats`, to read items and files the same way.

### Consequences

- Good: one node answers the question, and its output can go straight to a sheet or a person.
- Good: nothing is sent to a model, so there is no cost per call and no data leaves the engine.
- Bad: we own the code of the forecast, about 300 lines. See foresight-go below.
- Bad: `reconcile` holds both sides in memory, and matches one record with one record.
- Bad: `matched` can still be wrong when the real pair is missing.
- Neutral: scenarios, segments, ABC curves, planning and A/B tests can join this package later.

## Measurements

- **Forecast against statsmodels 0.15**, 100 made-up monthly series of five shapes, 12 to 60 months, 3 months
  ahead, choosing by AICc among the same four kinds: mean absolute error of 10.19 here and 10.17 there.
- **Margins**, 400 such series: 81% of the real numbers were inside the margin of 80%, and 96% inside that of
  95%. With the error of the fit alone it was 76% and 94%.
- **Reconcile**, 5,000 made-up payments over 300 days, one in ten without a pair. Equal amounts: 4,000 pairs
  found, none wrong. A fee of 1% with a tolerance of 1.01%: 1,330 `matched`, 13 of them wrong, and 2,146 in
  `review`. Before pairs with rivals went to `review`, 1,654 of 3,389 were wrong and looked sure.
- **Time**, on 4 CPUs: 100,000 records on each side in 1.2 s, 100,000 values for anomalies in 0.3 s, and
  200 series of 36 months in 4.4 s.

Real data has not been tried. Its patterns are less regular than these.

## Pros and Cons of the Options

### Workflows as examples

- Good: no new code.
- Bad: matching with a tolerance and a forecast cannot be made from the existing functions.

### Ask an AI model

- Good: reads messy descriptions well.
- Bad: another answer each time, a cost per record, and numbers that nobody can check.

### A Python worker

- Good: mature libraries, more models.
- Bad: a second service to deploy and scale, for the same error in our comparison.

### foresight-go

- Good: Go without dependencies, MIT, with more models (ARIMA, Theta, multiplicative seasons) and backtests.
- Bad: young (0.3.1). Its automatic choice leaves out seasons longer than 24 periods, so weeks have no
  yearly season.
- It was found after this code was written, and its accuracy was not compared with ours. It could replace
  `smoothing.go` without changing the inputs and outputs of `forecast`.

## More Information

- Code: `internal/packages/functions/data/analysis.go`, `reconcile.go`, `anomalies.go`, `forecast.go` and
  `smoothing.go`. Docs: [`analysis.md`](../packages/analysis.md).
- Hyndman and Athanasopoulos, [Forecasting: Principles and Practice](https://otexts.com/fpp3/), chapter 8.
