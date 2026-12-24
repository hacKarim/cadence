<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/logo-dark.svg">
    <img src="docs/images/logo.svg" alt="cadence" width="340">
  </picture>
</h1>

<p align="center">
  <b>Run AI coding agents on a schedule, unattended, and wake up to finished work.</b>
</p>

`cadence` is an open-source scheduler for AI agents such as Claude Code and
opencode. It runs agent workflows from cron, keeps each step inside an
OS-enforced sandbox, waits out usage limits and resumes the same session, and
shows every run in a terminal interface. One Go binary, no Docker, no cloud.

Want an agent that works on its own and comes back to you, like
[Claude Duet](https://claude.com/resources/webinars/meet-claude-duet), but
running on your own machine, on your own schedule, with your own tools?
`cadence` is the open-source, self-hosted engine for that:
[see how](#build-a-self-hosted-claude-duet-alternative).

![The cadence terminal interface: the scheduler is up, one run waits on a usage limit, one waits for approval, and the selected run shows its steps, on two agent backends, as a graph](docs/images/runs-flow.png)

## What you can do with it

### Run Claude Code overnight and have it finish

A long task started in the evening usually stops at the five-hour usage limit
and sits there until you come back. `cadence` parks the step at the limit,
waits for the reset, and continues the same agent session in the same folder.
No retry is spent and nothing is redone. If the machine restarts while it
waits, the scheduler picks the run up again.

### Schedule AI agents with cron

Put a workflow in `~/.cadence/workflows/` and it runs on its schedule:

- a morning summary of what merged, what broke and what is open,
- a weekly dependency or security audit,
- nightly triage of new issues,
- a codebase health report,
- any prompt you would otherwise remember to run by hand.

### Leave an agent unattended without handing it your machine

An agent that runs with no one watching should not be able to reach your SSH
keys, your other projects or your shell's credentials. Every `cadence` step
runs in a fresh folder that holds only the inputs it declared, under
`sandbox-exec` on macOS or `bubblewrap` on Linux. It is the containment people
build a Docker container for, without the container.

### Chain agents into a pipeline

Steps pass results to each other, fan out over a list, and run in parallel:
gather with a shell command, analyse with one agent, have a second model check
the first, publish with a script.

### Keep a human in the loop where it matters

Mark a step `approval` and the run stops there until you answer, from the
command line, the interface or the macOS menu bar. Everything before it has
already run; nothing after it does without you.

### Build a self-hosted Claude Duet alternative

[Claude Duet](https://claude.com/resources/webinars/meet-claude-duet) is
Anthropic's hosted, proactive agent: it checks your email, calendar and chats
every few hours, starts tasks on its own, asks before anything risky, and
sends you a morning brief. `cadence` gives you the same loop as open source,
on hardware you control:

| A proactive agent needs | In `cadence` |
|---|---|
| to check things on its own | a workflow on a cron: every minute, every hour, every morning |
| to act without being prompted | agent steps (Claude Code or opencode) that read what the check found and do the work |
| to ask before risky actions | `approval` steps: the run waits for your yes, from the terminal, the interface or the menu bar |
| standing permissions for routine work | steps without an approval run on their own; you choose which ones |
| to stay contained | every step in an OS-enforced sandbox, with only the inputs it declared |
| a task list and history | the terminal interface: every run, what needs you, a week calendar of what ran and what is planned |
| a morning brief | a scheduled workflow that writes it and notifies you |

What you get that a hosted agent does not give you: any tool your machine can
run (a script, a CLI, a browser, a local app), your data
staying on your machine, workflows you can read and version in git, and the
agent CLI and subscription you already pay for.

What you give up: `cadence` has no connector marketplace, no chat app and no
cloud computer. You write the checks yourself (a shell step is enough), it
runs only while your machine is on, and it reaches you through notifications,
not a conversation.

### Watch it from the macOS menu bar

CadenceBar (`contrib/menubar`) runs the scheduler from the menu bar, as a
metronome that shows what cadence is doing: it ticks while a workflow runs,
turns orange with a count when runs wait for your approval, red when one
failed, blue while one is parked on a usage limit. Its menu approves or rejects
waiting runs, lists when each workflow fires next, and opens the interface on
any run. Quit it and nothing is scheduled.

## How it compares

Each of these is good at something, and several do things `cadence` does
not. The table says what each one's documentation describes, including where
`cadence` comes up short.

| | `claude -p` in cron | Claude Code [`/goal`](https://code.claude.com/docs/en/goal) | [ralph-claude-code](https://github.com/frankbria/ralph-claude-code) | [claude-auto-resume](https://github.com/terryso/claude-auto-resume) | [claude-code-scheduler](https://github.com/jshchnz/claude-code-scheduler) | [Nightshift](https://github.com/marcus/nightshift) | [OpenClaw](https://docs.openclaw.ai/cron-jobs) | [Claude Duet](https://claude.com/resources/webinars/meet-claude-duet) | **cadence** |
|---|:-:|:-:|:-:|:-:|:-:|:-:|:-:|:-:|:-:|
| **Runs on a schedule** | ✅ | ❌ | ❌ | ❌ | ✅ native OS schedulers | ✅ | ✅ | ✅ scheduled tasks, checks every few hours | ✅ |
| **Keeps working until the task is done** | ❌ | ✅ | ✅ | ❌ | ❌ | ❔ | ❔ | ✅ in its cloud computer | ❌ runs each step once |
| **Multi-step workflows** | ❌ | ❌ | ❌ | ❌ | ❌ | ⚠️ a set of built-in tasks | ❔ | ⚠️ it plans the steps; you do not define them | ✅ graph, fan-out, conditions |
| **Sandbox** | ⚠️ Claude Code's own, opt-in | ⚠️ same | ⚠️ same | ⚠️ same | ⚠️ same | ❔ | ⚠️ Docker, opt-in | ✅ its own cloud computer | ✅ on by default, per step; files only, network open |
| **At a usage limit** | ❔ | ⚠️ waits while the session stays open | ✅ waits for the reset | ✅ waits, then resumes | ❔ | ✅ stays under a budget so it is not reached | ⚠️ retries, falls back to another model | ❔ shares your Claude plan limits | ✅ waits, resumes the same session, also after a restart |
| **Spending budget** | ❔ | ❔ | ⚠️ calls per hour | ❌ | ❔ | ✅ | ❔ | ❔ | ❌ |
| **Approval before acting** | ❌ | ✅ permission prompts | ❔ | ❔ | ❔ | ⚠️ results arrive as pull requests | ✅ exec approvals | ✅ before sending, paying, signing, deleting | ✅ approval steps |
| **Seeing what ran** | ❌ your own logs | ✅ the session | ✅ live tmux dashboard | ❔ | ✅ history and logs commands | ✅ morning report | ✅ web UI with run history | ✅ Tasks tab in its app | ✅ terminal interface |
| **Windows** | ✅ | ✅ | ❔ | ❔ | ✅ | ❔ | ❔ | ⚠️ web, iOS, Android and Mac apps | ❌ |
| **Agents** | Claude | Claude | Claude | Claude | Claude | Claude, Codex, Copilot | its own | Claude (Opus 5.5) | Claude, opencode |

✅ yes · ⚠️ partly, as noted · ❌ no · ❔ not found in the project's
documentation, which is not the same as no. Read in December 2026; none of the
other tools were run for this comparison, so check their own pages before
deciding. `cadence`'s usage-limit handling is tested against recorded CLI
output and has not yet met a live limit.

**Pick something else when:**

- you want one task driven to completion in a session you keep open: `/goal`,
  or ralph-claude-code for a loop with exit detection;
- you only need an interactive session to survive a usage limit:
  claude-auto-resume, or Claude Code's own auto-continue;
- you want scheduled prompts with nothing new to learn, or you are on Windows:
  claude-code-scheduler;
- you want maintenance pull requests that stay inside a spending budget:
  Nightshift;
- you want a whole assistant with chat channels and a web UI: OpenClaw;
- you want a hosted agent that reads your email, calendar and chats through
  thousands of connectors and talks to you in an app, with nothing to run:
  Claude Duet.

**Pick `cadence` when** the work is several steps, runs with nobody watching,
and you want each step contained by default and the whole run visible
afterwards. Its terminal interface shows every run by day, each step's state,
tokens and cost, what the agent is doing right now, the files it touched, and
the workflow as a graph.

## Quick start

You need Go 1.24+ and an agent CLI on your `PATH`: the
[Claude CLI](https://github.com/anthropics/claude-code) or
[opencode](https://opencode.ai).

```bash
git clone https://github.com/hacKarim/cadence.git
cd cadence
go build -o cadence ./cmd/cadence
./cadence doctor      # the sandbox in effect, and which agent CLIs are found
```

A workflow, `hello.yaml`:

```yaml
name: hello
schedule: "0 0 9 * * 1-5"     # second minute hour day month weekday
steps:
  - id: gather
    run: git log --oneline -5
    outputs:
      commits: { from: stdout, as: raw }

  - id: summarise
    needs: [gather]
    agent:
      prompt: |
        Summarise these commits in two sentences.

        {{ .steps.gather.outputs.commits }}

  - id: publish
    needs: [summarise]
    run: echo {{ sh .steps.summarise.result }}
```

```bash
cadence validate hello.yaml   # check it, run nothing
cadence run hello.yaml        # run it now
cadence                       # open the interface
```

To run it on its schedule, put the file in `~/.cadence/workflows/` and start
the scheduler with `cadence daemon`, or press `s` in the interface.

On macOS you can run the scheduler from the menu bar instead (needs the Xcode
command line tools for `swiftc`):

```bash
contrib/menubar/build.sh            # builds and installs ~/Applications/CadenceBar.app
open ~/Applications/CadenceBar.app
```

Details in [contrib/menubar/README.md](contrib/menubar/README.md).

## How it works

Each part below is covered in full in the [reference](docs/reference.md).

**Workflows.** A YAML file of steps. A step is a shell command (`run:`) or an
agent call (`agent:`). Steps name what they depend on (`needs`), receive files
(`inputs`), publish values (`outputs`), and can fan out over a list
(`for_each`) or run conditionally (`if`). Each has its own timeout, retries
and cache.

**Scheduling.** Six-field cron with a timezone. A workflow that is still
running when its next slot arrives is skipped, queued or run alongside, as
you choose. `cadence daemon install` makes the scheduler a login service.
Named `resources` keep two workflows from using the same thing at once.

**Sandbox.** Every step runs in a fresh folder that holds only its declared
inputs, with an environment built for it, under `sandbox-exec` on macOS or
`bubblewrap` on Linux. A step cannot read another step's files, your shell's
credentials, or anything else it was not given. One step can opt out with
`sandbox: false`, and the workflow says so every time it runs.

**Usage limits.** A step refused by a usage limit is parked until the reset,
then continues the same agent session in the same folder. No retry is spent
and no work is paid for twice. If the machine restarts while it waits, the
scheduler picks the run up again.

![A run that stopped while waiting on a usage limit: it is shown as waiting, with the time the scheduler continues it](docs/images/usage-limit.png)

**Approval.** A step marked `approval` stops the run until you answer, from
the command line or the interface, with an optional time limit:

```yaml
- id: publish
  approval: "Publish this release?"
  approval_timeout: 30m
  run: ./publish.sh
```

**Memory.** There is none, on purpose. Every run starts from the workflow
file and its declared inputs, and an agent keeps nothing from the run before.
A shared memory would be a channel between steps that the sandbox exists to
close, and it would let text an agent read on Monday (a web page, an incoming
message) become an instruction it follows on Tuesday, with nobody having
approved it. What does persist is explicit: the run history, each step's
outputs, the cache, and the agent session of a step waiting on a usage limit.
A workflow that needs to carry something forward names a file for it with
`allow`, so the dependency is visible in the YAML and in review.

**Agent backends.** `claude` by default, `opencode` with
`agent: { backend: opencode }`. One workflow can use both, for instance to
have a second model check the first.

**Interface.** Six views of a run: output, live agent activity, sub-agents,
files touched, timeline and graph. `a` and `x` approve or reject, `s`
switches the scheduler.

## FAQ

**Does cadence resume Claude Code automatically after the usage limit resets?**
Yes, for agents it started. The step is parked until the reset time the CLI
reports, then the same session continues. A run that died while waiting is
continued by the scheduler once the limit has reset.

**How is this different from `claude -p` in a cron job?**
Cron starts one prompt and stops caring. `cadence` adds multi-step workflows,
a sandbox per step, waiting and resuming at usage limits, approval gates, and
a record of every run with its output, tokens and cost.

**Is it safe to run an AI agent unattended?**
Safer than running it in your own shell: a step sees only its own folder and
declared inputs, and the kernel enforces that. It is not a guarantee. The
sandbox does not restrict the network, and a step you grant
`elevated_permissions` or `sandbox: false` has what you gave it.

**Do I need Docker or a cloud account?**
No. It is one binary that uses the sandbox your OS already has, and the agent
CLI and subscription you already use.

**Which agents does it work with?**
The Claude CLI by default and opencode per step or per workflow. One workflow
can use both.

**Is cadence an open-source alternative to Claude Duet?**
For the engine, yes: scheduled checks, agents that act on what they find,
approval before risky steps, a sandbox and a record of every run, all
self-hosted. It is not a hosted assistant: there is no chat app or connector
marketplace, and it runs only while your machine is on. `cadence` is an
independent project, not affiliated with Anthropic.

**Does it see sessions I started myself in Claude Code?**
Not yet. It manages the agents it launches.

## Commands

```
cadence                            the interface
cadence tui [run-id]               the interface, opened on one run
cadence run <workflow.yaml>        run now
cadence run <wf> --resume <id>     continue a failed or interrupted run
cadence validate <workflow.yaml>   parse and check without running
cadence runs [workflow]            recent runs
cadence next                       when each scheduled workflow fires next
cadence logs <run-id> [step]       what a run produced
cadence approve|reject <run-id>    answer a run that stopped for approval
cadence daemon [--dir DIR]         the scheduler, in this terminal
cadence daemon install|uninstall   the scheduler as a service
cadence doctor                     sandbox and agent CLI status
```

Everything is kept under `~/.cadence`, or `$CADENCE_DATA`.

## Limits

- Single machine, single user.
- It sees only the agents it starts. A session you open yourself in an agent
  CLI is not listed and not resumed.
- Usage-limit handling is tested against the CLI's recorded output, not yet
  against a live limit.
- Continuing a run after a restart needs the scheduler running, and the
  machine awake.
- On opencode, a step cannot restrict its tools, and sub-agents are not shown.

The [reference](docs/reference.md#known-limits) has the complete list.

## Roadmap

Sessions started by hand, spending budgets, item-level resume, gates that take
an answer, more agent backends, a container sandbox, run reports, an MCP
server over the run history.

## Development

```bash
go test ./...                     # unit tests: no network, no model calls
go test -tags integration ./...   # also exercises the real sandbox
```

## License

MIT. See [LICENSE](LICENSE).
