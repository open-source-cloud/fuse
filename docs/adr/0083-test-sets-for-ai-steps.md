# 0083. Test sets for AI steps

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

A new prompt or a cheaper model looks good on the two or three inputs its author tries, and gets worse on
others. The engine had no way to try a change on many saved inputs and say how much better or worse it is.
How can someone score a step, or a whole workflow, without sending an e-mail for each example?

## Decision Drivers

- A test must never change anything outside the engine.
- For classification, one number is not enough: a missed label and a wrong label cost differently.
- Scores of two prompts, models or workflow versions must be comparable.
- The step must behave in a test as it does in a real run.
- The spending limits of [ADR-0058](0058-ai-spending-limits.md) hold.

## Considered Options

- The evaluation of adk-go.
- Real executions with a "test" flag that every function has to respect.
- A small runner that drives the engine's state machine in one process, with a list of allowed functions.

## Decision Outcome

Chosen option: **a small runner with a list of allowed functions.**

adk-go is the library for models ([ADR-0047](0047-adk-go-for-models-and-agents.md)), but its Go version has
no evaluation: in v2.11.0 the routes for it answer 501. The code we need is the comparison of values and
the counts, which has nothing about a provider in it.

A flag on real executions fails open. One function that forgets to look at it sends the message, and
packages from outside do not know the flag at all. It would also mix tests with executions in triggers,
failure notices, retention and metrics.

- **Runner.** `internal/testset` uses `workflow.Workflow`, the state machine of the engine, so mappings,
  conditions, retries and error edges are the same code. It has no way to reach the actors.
- **Allowed functions.** A list in the code names the functions that change nothing. Everything else is not
  called and needs a mock. A second check accepts only functions compiled into the engine. An agent runs
  only when its tools are all on the list.
- **One step.** A test of a step runs a workflow made of a trigger and the step, with the values the real
  edges fix. Overrides replace inputs in memory, so trying a prompt does not create a workflow version.
- **Score.** Label checks count true positives, false positives and false negatives per label. Precision,
  recall and F1 are computed when read. An example without an answer counts as wrong.
- **Storage.** Scores are rows, in normalized tables. Examples, mocks, plans and answers have any shape, so
  they are JSON in the object store under their hash. A comparison uses the examples whose hash is the same
  in both runs.
- **Replicas.** A run has an owner with a heartbeat. Results are saved one by one, and another replica goes
  on with the ones left. Nothing polls ([ADR-0051](0051-idle-engine-stops-polling-the-database.md)): a run without an owner is found
  when a replica starts and when someone reads the run.
- **Spending.** Each example is a run of its own for the limit per run, counted in memory because it is not
  a stored execution. Its cost goes to the day and month of the workflow like any other.

### Consequences

- Good: a new function is safe by default, because it is not on the list.
- Good: a test costs only its model calls, and leaves nothing in the executions.
- Bad: the loop of `foreach` and the wait for a function exist twice, in the workflow actor and in the
  runner. A change in one has to reach the other.
- Bad: a test does not cover the actors, the timeouts of a waiting step or the steps with effects.
- Bad: a test can use up the daily budget of its workflow.
- Neutral: test sets are kept until someone deletes them.
