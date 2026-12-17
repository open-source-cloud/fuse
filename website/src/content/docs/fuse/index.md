---
title: What is Fuse
description: Fuse is an open-source workflow engine. It runs the steps of a job in order, keeps track of each one, and recovers when something fails.
---

Most business processes are a list of steps. A new order comes in, someone checks the stock,
someone issues an invoice, someone tells the customer. When software does these steps, you need
something that remembers which step ran, what it returned, and what to do when one of them fails.
That something is a **workflow engine**, and Fuse is ours.

Fuse is built by [Uranus Technologies](https://uranus.com.br), a software company in Curitiba,
Brazil. Gustavo Bertoi and Daniel Alves (software architect and co-author) started it to run the
automations and AI agents we build for our clients. It is open source under the Apache-2.0 license.

## What it does

- **Runs workflows you describe as data.** A workflow is a JSON file: a list of steps (nodes)
  and the connections between them (edges). You send it to Fuse over HTTP.
- **Keeps each step isolated.** Every step runs as its own small process (an *actor*). If one
  step crashes, the others keep going, and Fuse can retry it.
- **Remembers where it stopped.** Fuse writes each step to a journal, so a workflow can wait for
  hours, survive a restart, and continue from the last step that finished.
- **Waits for people and other systems.** A step can pause until someone approves it or until an
  outside service calls back.
- **Talks to AI models.** Steps can call a language model, run an agent with tools, or extract
  structured data, with usage tracked per run.

## Who it is for

- **Developers** who want to automate a process without writing the retry, timeout and recovery
  logic by hand.
- **AI agents** that need a reliable place to run multi-step work. Agents drive Fuse through the
  same HTTP API people use; see [For AI agents](/fuse/agents/).
- **Teams that run their own infrastructure.** Fuse is one binary or one container. It runs on a
  laptop, on Kubernetes, or on a platform such as Laravel Cloud.

## Where to go next

1. [Quickstart](/fuse/quickstart/): run Fuse on your machine and execute a first workflow in a few minutes.
2. [How it works](/fuse/concepts/): the handful of ideas you need (workflow, node, edge, package, execution).
3. [HTTP API](/fuse/reference/api/): every endpoint, with examples.
4. [Architecture decisions](/fuse/architecture/): why Fuse is built the way it is.
