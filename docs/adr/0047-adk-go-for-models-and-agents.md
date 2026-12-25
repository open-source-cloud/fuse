# 0047. adk-go for models and agents

- Status: Accepted
- Date: 2026-12-23
- Deciders: Gustavo Bertoi

## Context and Problem Statement

[ADR-0006](0006-llm-provider-abstraction-and-multi-provider-strategy.md) kept model access in house:
our own message types in `pkg/llm`, one mapping for OpenAI-compatible backends, one for Anthropic,
and our own agent loop. It rejected adk-go, which at the time only spoke Gemini well. adk-go v2
(`google.golang.org/adk/v2`) now has models for Gemini, Anthropic and any Chat Completions endpoint,
which are the five backends Fuse supports. Should Fuse keep maintaining its own layer?

## Decision Drivers

- Less provider code to maintain, and new model features without new mappings.
- Saved workflows must keep working: the `ai/*` functions keep their names, inputs and outputs.
- Fuse keeps what is its own: the workflow, retries, credentials per environment, tool rules.

## Considered Options

- Keep `pkg/llm` and the in-house agent loop.
- Use adk-go models only, with our own loop.
- Use adk-go for models and for the agent loop, and delete ours.

## Decision Outcome

Chosen option: **adk-go for models and for the agent loop.** One dependency replaces the message
types, two provider mappings and the loop. An agent is still a step inside one workflow node: adk-go
drives the turns, and Fuse decides which tools exist, runs them and shapes the output.

- `internal/llm` holds named providers built per environment
  ([ADR-0031](0031-settings-secrets-and-environments.md)). A provider returns an adk-go `model.LLM`.
  OpenAI, OpenRouter and Ollama use Chat Completions; Anthropic and Gemini use their own protocol.
- `ai/agent` runs an adk-go `llmagent` in an in-memory session that lives as long as the node. Since
  [ADR-0070](0070-agent-runs-survive-a-restart.md) the session is stored.
  Fuse functions, bound tools ([ADR-0042](0042-agent-tool-credentials-bound-on-the-node.md)) and MCP
  server tools are adk-go tools that call the same code as before.
- `ai/chat` and the data functions make one model call each, without an agent.
- Usage metrics ([ADR-0029](0029-llm-cost-and-usage-tracking-and-budgets.md)) come from a wrapper
  around `model.LLM`, so every call is counted in one place.

Where adk-go's defaults did not fit, Fuse sets its own:

| adk-go default | Fuse |
| --- | --- |
| Adds the agent's name to the system prompt and expands `{placeholders}` | The author's prompt is sent as written |
| Runs the tools of one turn in parallel | Runs them in the order the model asked, since they may have effects |
| Fails the run when tool arguments are not valid JSON | Tells the model and asks again, at most twice per turn |
| Compacts context between runs | Trims within the run ([ADR-0028](0028-agent-prompt-context-and-memory-model.md)) |
| Sends `OPENAI_API_KEY` to any endpoint configured without a key | Only OpenAI itself may use it |

### Consequences

- Good: two provider mappings, the message types and the loop are gone.
- Good: Gemini runs on its own API, and `LLM_GEMINI_BASE_URL` is no longer needed. A configuration
  that still points at Gemini's OpenAI-compatible endpoint keeps working.
- Good: context trimming never separates a tool call from its result, and the summary of dropped turns
  goes in the user's turn instead of the system prompt.
- Bad: adk-go marks its OpenAI and Anthropic models as experimental, so an upgrade may break us. The
  tests in `internal/llm` check the requests each backend receives.
- Bad: `pkg/llm` was importable by other modules and is removed. No other public package used it.
- Neutral: tokens of a turn whose tool arguments could not be read are not counted, because adk-go does
  not report them.
- Neutral: Anthropic answers may use up to 8192 tokens instead of 4096, and an Anthropic provider with
  its own base URL needs an explicit key.
- Neutral: metrics name the model that answered, also when the node left `model` empty.

## Pros and Cons of the Options

### Keep `pkg/llm` and our loop

- Good: nothing to migrate, few dependencies.
- Bad: every new model feature needs a mapping per provider.

### adk-go models, our loop

- Good: full control of each turn.
- Bad: we would maintain a loop that adk-go already has, and translate its tools ourselves.

### adk-go for both (chosen)

- Good: least code of our own, and one set of types from the model to the tool.
- Bad: we depend on its behavior in the places listed above.

## More Information

- Supersedes [ADR-0006](0006-llm-provider-abstraction-and-multi-provider-strategy.md).
- Code: `internal/llm`, `internal/packages/functions/ai`, `internal/app/di/llm.go`.
- adk-go: <https://github.com/google/adk-go>
