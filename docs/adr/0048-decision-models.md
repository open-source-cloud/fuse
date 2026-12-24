# 0048. Decision models through OpenRouter

- Status: Accepted
- Date: 2026-12-23
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Workflows branch on questions such as "is this a refund?" or "which team should answer?". A chat model
answers with text and a confidence it makes up. Decision models, such as Jev from Typesafe, return the
probability of each possible answer, for a fraction of the price. How should Fuse offer them?

## Decision Drivers

- A workflow must be able to set a threshold and send doubtful cases to a person.
- adk-go ([ADR-0047](0047-adk-go-for-models-and-agents.md)) has no interface for these models.
- Inputs are often personal data.

## Considered Options

- Use a chat model with structured output for every decision.
- Wrap decision models as adk-go models.
- A small port of our own next to the adk-go models, and a new function.

## Decision Outcome

Chosen option: **a port of our own and a new function, `ai/decide`.** `llm.Decider` is an optional
capability of a provider. Only OpenRouter has it, through its
[decisions endpoint](https://openrouter.ai/docs/guides/features/decisions-v1), and it uses the key and
base URL the provider already resolves per environment.

- `ai/decide` answers yes/no, choice and score questions. `ai/classify` can use the same models through
  `decisionModels`.
- A refusal, an answer outside the options or a probability below `minProbability` is undecided. There is
  no default answer.
- One model answers all questions of a node, because probabilities of different models are not
  comparable. The next model is asked only when a request fails.
- Requests ask for zero data retention and no data collection unless the node turns that off.

### Consequences

- Good: branches rest on a probability the workflow can compare with a threshold.
- Good: no change for providers that lack such models.
- Bad: `ai/decide` depends on OpenRouter, and a second backend needs its own implementation of the port.
- Bad: the default models are named in the code and will age.
- Neutral: the API's value and box questions are not offered. `ai/extract` covers values.

## Pros and Cons of the Options

### Chat model with structured output

- Good: works on every provider.
- Bad: the confidence is text the model wrote, not a measure.

### Decision models as adk-go models

- Good: one interface.
- Bad: questions and probabilities would travel as JSON inside chat text, which the interface was not
  made for.

### Own port and function (chosen)

- Good: types say what the API does.
- Bad: one HTTP client of our own to maintain.

## More Information

- Code: `internal/llm/decide.go`, `internal/packages/functions/ai/decide.go`.
- Usage: [AI-DATA.md](../AI-DATA.md).
