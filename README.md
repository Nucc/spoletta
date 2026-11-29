# Spoletta

**Draw how your work moves from state to state. Spoletta runs it, with AI
agents doing the steps in between.**

Spoletta is a visual builder and engine for workflows that AI agents, bash
scripts, people and services such as GitHub and Slack carry out together.
You draw the process on a board: what the work is about, the states it goes
through, and what moves it on. Spoletta runs it on your own servers, giving
each agent one job, known inputs and a contract for what it hands back.

[![A run of Review pull request: three reviewer agents check the change at once, while the security reviewer's conversation streams in the run's panel](docs/images/review-run.png)](https://www.youtube.com/watch?v=XBfD4u-G6xM)

▶ **[Watch the demo](https://www.youtube.com/watch?v=XBfD4u-G6xM)** (4
minutes). An agent implements a change and opens its pull request. Three
reviewer agents check it at once, and a fourth sums up their findings. An
engineer approves it from their inbox. Meanwhile a task board shows each pull
request moving from state to state.

The full documentation is at **[spoletta.com/docs](https://spoletta.com/docs)**.

## Why

Give an agent a long prompt and every tool, and it may well get there. But
then the process is hidden in a prompt:

- you can't see where a run is or why it went one way;
- nobody can sign off halfway;
- a failure at the ninth step means starting again from the first;
- changing the process means rewording the prompt and hoping.

Most of what engineering teams do already follows a process. A ticket is
triaged, a bug is fixed, a risky change waits for the tech lead, a release is
written up and announced. Each is a state machine nobody wrote down.
Spoletta has you write it down, as a board, and runs it. The process, not
the agent, decides what happens next.

## What it solves

**"I can't tell what the agent did, or why."** Every process that runs is a
step you can open. It shows what the step took and what it handed back, the
agent's whole conversation, the files it changed, its log and what it cost.
Watch a run on the board as it goes, lay it out on a timeline, or put it
beside another run to see where the two parted.
→ [Debugging a run](https://spoletta.com/docs/debugging)

![An agent's terminal: the tests it wrote pass, it pushes the branch, opens the pull request and hands it in, beside the files it changed](docs/images/agent-terminal.png)

*An agent at work. The tests it wrote pass, so it pushes the branch, opens
the pull request and hands it in. The files it changed are listed beside.*

**"It failed at step nine, so we start again."** Re-run an ended run from
any process, editing what that process takes. What came before it is kept.
Before a flow depends on a process, try that process alone on inputs you
give. → [Re-runs](https://spoletta.com/docs/reruns),
[Trying one process](https://spoletta.com/docs/trying)

**"The agent's output is never quite what the next step needs."** Each object
passed between steps has a known shape, and an agent hands in its work
through a tool that checks it against that shape. A reply that doesn't fit
goes back to the agent once, with what was wrong. A step that still fails
goes to a handler you draw rather than on through the flow.
→ [What a step sees](https://spoletta.com/docs/step-contracts),
[Handling failure](https://spoletta.com/docs/failures)

**"Agents go round in circles and run up the bill."** A reviewing agent gets
a set number of rounds. Any other loop asks a person before it goes round too
often. Steps take timeouts and retries. A project's owners cap what each run
and each person may spend. Runs end; they don't spin.
→ [Handling failure](https://spoletta.com/docs/failures)

**"Some decisions aren't the agent's to make."** Rules on the board pick the
branch, such as a fix whose risk scores 7 or more waiting for the tech lead,
so anyone can read the rule and change it. A review goes to the people whose
role it names. They see it in their inbox and hear about it by email or
Slack, with reminders while it waits. Past a time limit, the review is handed
on or fails over to a handler you drew.
→ [People in the loop](https://spoletta.com/docs/people)

![The engineer's approval: the reviewers' findings summed up beside the pull request, to approve or send back with instructions](docs/images/engineer-approval.png)

*The engineer's turn. The three reviews are summed up beside the pull
request, to approve it or send it back with instructions.*

**"Nobody knows which tickets are already being worked on."** Work outlives
any one run. A ticket or a pull request is a shared record with its state
and full history, and every flow reads and writes the same records, so the
same issue isn't worked on twice. A task board lays the records out in a
column per state. When you press Play, it hands each record to the flow
that takes records in its state, and marks any record that gets stuck.
→ [Structs](https://spoletta.com/docs/structs),
[Task boards](https://spoletta.com/docs/task-boards)

![A task board of pull requests: a column for each state, with the flows that move them between states drawn above the columns](docs/images/task-board.png)

*Pull requests on a task board, a column per state. Above the columns are the
flows that move them from one state to the next.*

**"Changing the process means rewording a prompt and hoping."** Every save
is a version, and you can diff any two. Schedules, webhooks and the API run
the version you published while you go on editing the draft. The whole setup
exports as YAML, to keep in git and review in a pull request. Each flow's
assistant changes the board from a description of what you want, then
highlights what it changed.
→ [Versions](https://spoletta.com/docs/versions),
[The flow assistant](https://spoletta.com/docs/assistant)

![The assistant beside the review flow: asked for a performance reviewer, it added one, and the board highlights the eight changes](docs/images/assistant.png)

*Asked for a performance reviewer, the assistant added one and said what it
did. The board highlights what changed.*

**"We're not handing an agent our keys."** Agents and scripts never hold a
model key or a service's secret. They reach models, MCP servers and your
services through Spoletta's proxies, with tokens that end with the step.
Outside development, each step runs in a container or Kubernetes pod of its
own. That pod reaches
only Spoletta, and through it only the internet hosts you allow. An audit log
records every token handed out and every call made with a credential.
→ [Keeping steps safe](https://spoletta.com/docs/security)

**"It has to fit how we run things."** Spoletta is a Go webapp on MySQL with
few dependencies. Run as many replicas as you like: when a replica stops for
a deploy, another takes over its runs, and reviews keep waiting. Each team
works in a project of its own, with its own flows, keys, settings and audit
log, which nothing in another project reaches. Other systems start flows over
an HTTP API or through signed webhooks, and flows run on schedules.
→ [Projects](https://spoletta.com/docs/projects),
[Starting flows over the API](https://spoletta.com/docs/api)

## How it works

The board is modelled on OPM, the Object-Process Methodology (ISO 19450):

- **Objects** are what the work is about: a ticket, a patch, a pull request.
  Each holds JSON of a known shape and can be in one of several **states**,
  such as *bug* or *feature*, *approved* or *changes requested*.
- **Processes** make objects, change them, or move them to another state.
  Each process is carried out by one of these:
  - an AI coding agent (pi, or Claude Code if you build it in) working in git
    checkouts of your repositories;
  - a bash script;
  - a person;
  - a connector to GitHub, Slack, Google Sheets or any HTTP API.

Processes connect through the objects they make, not through arrows from one
step to the next. A process runs once what it takes exists, or when an
object enters the state it waits for. So you can swap an agent for a script,
or a script for a person, and what comes before and after stays as it is.
Every board also reads back as plain sentences, which agents are given too,
so each agent knows the process it is part of.

![A flow on the board: an agent triages a ticket, a bug is fixed and either merged or sent to the tech lead by its risk, a feature is planned](docs/images/board.png)

→ [Core concepts](https://spoletta.com/docs/concepts),
[What is OPM](https://spoletta.com/docs/opm)

## Try it

```sh
podman compose up --build
```

Then open http://localhost:8080, give it a model provider (see
[Installing](docs/INSTALL.md#models)) and start from a template. There are
templates for triaging a ticket, a fix approved by its risk, a writer and a
critic, a daily Slack digest, answering each question of a list, and an
expense claim. Installing with
[Docker](https://spoletta.com/docs/install-docker),
[Podman](https://spoletta.com/docs/install-podman) or on
[Kubernetes](https://spoletta.com/docs/install-kubernetes) is in the docs,
and so is [your first flow](https://spoletta.com/docs/quickstart).

## Documentation

**[spoletta.com/docs](https://spoletta.com/docs)** is the user manual: it
covers building, running and debugging flows, installing Spoletta, and
keeping it safe.

For operating and changing Spoletta, this repository has:

- [Installing](docs/INSTALL.md): what to set before others reach it.
- [Authoring flows](docs/FLOWS.md): OPM as Spoletta uses it, how a run
  goes, and worked examples.
- [Setup files](webapp/SETUP.md): the YAML format, field by field.
- [Sandboxes](docs/SANDBOX.md), [Secrets](docs/SECRETS.md),
  [Replicas](docs/REPLICAS.md) and [Projects](docs/PROJECTS.md): how each
  works and how to run it.
- [Migrations](docs/MIGRATIONS.md) and [Development](docs/DEVELOPMENT.md):
  building, testing and the code's layout.

## License

Apache License 2.0, see [LICENSE](LICENSE). The name "Spoletta" is not
licensed for use by derivative works; see [NOTICE](NOTICE).
