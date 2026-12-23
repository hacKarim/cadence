# cadence reference

The full detail behind the [README](../README.md): every workflow key, and
exactly how scheduling, the sandbox, usage limits, approval and the interface
behave.

- [Scheduling](#scheduling)
- [Workflows](#workflows)
- [Sandbox](#sandbox)
- [Usage limits](#usage-limits)
- [Approval](#approval)
- [The interface](#the-interface)
- [Commands, resume and cache](#commands-resume-and-cache)
- [Known limits](#known-limits)

## Scheduling

`schedule` is six-field cron with an optional `timezone`. `cadence daemon`
watches `~/.cadence/workflows/` (or `--dir`), and `cadence daemon install`
registers it as a launchd agent or systemd user service that starts at login
and is restarted if it exits.

- **`concurrency`** decides what a trigger does while a run is still going:
  `skip` (default, recorded as a skipped run), `queue` or `allow`. The lock is
  in the database, so a manual run and the daemon cannot start the same
  workflow twice.
- **`catchup`.** Schedules missed while the daemon was down are dropped;
  `catchup: true` fires once for the gap, never once per missed slot.
- **`resources`** names things only one step at a time may use, across every
  workflow on the machine. A step waits until they are free:

  ```yaml
  - id: migrate
    resources: [staging-db]
    run: ./migrate.sh
  ```

- **Dead holders are taken over.** A workflow lock or a resource held by a
  process that no longer exists is released, and its run is marked
  interrupted.
- **`notify`** posts run events to a Slack or Discord webhook.

## Workflows

A workflow is a YAML file: a name, an optional schedule, and steps. A step is
either `run:` (a shell command) or `agent:` (a call to an agent CLI).

| Step key | Meaning |
|---|---|
| `needs` | steps that must finish first; also bounds what the step may reference |
| `if` | run the step only when the condition holds |
| `for_each`, `when_item`, `max_parallel` | fan out over a list, filter its items, bound how many run at once |
| `inputs` | files staged into the step's folder before it starts |
| `outputs` | values lifted from a file, stdout or the agent's result, as JSON or raw text |
| `env` | environment entries; `${VAR}` expands from your shell at load time |
| `allow` | paths outside the sandbox the step may read and write |
| `timeout`, `retries`, `backoff` | applied per item |
| `on_item_failure` | `continue` (default) or `fail_fast` |
| `cache` | `never` (default), `daily` or `always` |
| `approval`, `approval_timeout` | stop and ask first ([Approval](#approval)) |
| `resources` | named locks held while the step runs ([Scheduling](#scheduling)) |
| `sandbox`, `cwd` | opt one step out of the sandbox ([Sandbox](#sandbox)) |

An `agent:` block takes `prompt`, `backend`, `model`, `tools`, `extract` and
`elevated_permissions`.

Workflow keys: `name`, `description`, `schedule`, `timezone`, `concurrency`,
`catchup`, `require_sandbox`, `defaults`, `notify`, `usage_limit`.

Values are Go templates with a fixed helper set (`json`, `trim`, `lines`,
`indent`, `default`, `file`, `sh`); none of them can read files or run
commands. Two checks happen before anything runs:

- **References.** A template that reads `.steps.<id>` outside the step's
  `needs` closure fails validation, so `needs` is what actually bounds what a
  step can see.
- **Shell quoting.** A step's result is outside text. `{{ sh <value> }}` makes
  it one literal shell word; `validate` and `run` warn about a result used in
  `run:` without it, or with it inside quotes.

Fan-out and declared outputs, from
[`examples/research-funnel.yaml`](../examples/research-funnel.yaml):

```yaml
- id: analyse
  needs: [screen]
  for_each: '{{ .steps.screen.outputs.candidates }}'
  max_parallel: 4
  cache: daily
  inputs:
    figures.json: '{{ .item | json }}'
  agent:
    tools: [Read, Write, WebSearch]
    prompt: Read figures.json and analyse {{ .item.ticker }}.
  outputs:
    verdict: { from: stdout, as: raw, regex: '"verdict":"([a-z-]+)"' }

- id: challenge
  needs: [analyse]
  for_each: '{{ .steps.analyse.items }}'
  when_item: '{{ eq .item.outputs.verdict "under-valued" }}'
  inputs:
    report.md: '{{ .item.result }}'      # the only file this step can see
  agent:
    tools: [Read]
    prompt: You are the sceptic. Read report.md and find out whether it is wrong.
```

The examples in [`examples/`](../examples/) are parsed and validated by the test
suite.

### Agent backends

`backend` picks the CLI that runs an agent step: `claude` (the default) or
`opencode`. It can be set per step or in `defaults`, so one workflow can use
both, for instance to have a second model check the first:

```yaml
- id: report
  agent:
    prompt: Write the report.

- id: challenge
  needs: [report]
  inputs:
    report.md: '{{ .steps.report.result }}'
  agent:
    backend: opencode
    model: provider/model        # optional; opencode's own default otherwise
    prompt: Read report.md and say whether its claim is supported.
```

Both run in the same sandbox, are continued after a usage limit, and appear
in the interface with their tool calls, tokens and cost. `defaults.model`
applies only to steps on the default backend, since a model name belongs to
one backend. Differences on opencode:

- `tools` is refused at validation: opencode cannot restrict tools from the
  command line, and ignoring the list would widen the step silently.
- `elevated_permissions: true` maps to opencode's `--auto`.
- A rate or quota refusal is recognised from the error text and carries no
  reset time, so `cadence` tries again every 30 minutes.

## Sandbox

Every step item gets a fresh directory tree:

```
<run>/<step>/<item>/
    work/      the working directory, holding only the declared inputs
    work/out/  where the step writes results
    meta/      stdout, stderr and metadata, owned by the engine
```

- **A step reads only what it declared.** In the example above the sceptic
  sees `report.md` and nothing else: the analyst's reasoning and every
  sibling's files are unreachable because the kernel denies the read, not by
  convention.
- **The environment is built, not inherited.** A step gets `PATH`, `HOME`, a
  short allowlist and its own `env:`. Credentials in your shell do not reach
  it; the agent CLI's own credentials reach agent steps only.
- **The kernel enforces it**: `sandbox-exec` on macOS, `bubblewrap` on Linux.

Where neither is available, `cadence` falls back to a `confined` backend that
sets only the directory and environment. `cadence doctor` and the interface
say so, and `require_sandbox: true` refuses to run that way.

A step whose work the sandbox cannot host (a headless browser, an agent that
must run inside its own project) can opt out:

```yaml
- id: build
  sandbox: false
  cwd: ~/Code/site        # optional; without it the step runs in its own folder
  run: npm run build
```

It can then read and change anything you can. It is a per-step choice that
`validate` and `run` name every time, and `require_sandbox: true` refuses it.

Agent steps run without blanket permissions (`--dangerously-skip-permissions`
on Claude, `--auto` on opencode). One that needs them asks with
`agent: { elevated_permissions: true }`.

## Usage limits

When the agent CLI is refused by a usage limit, the item is parked until the
window resets and then carries on:

```
cadence: step "analyse" item 3 parked: five_hour limit reached, resets Tue 19:49 CET; waiting until Tue 19:50 CET
```

![A run that stopped while waiting on a usage limit: it is shown as waiting, with the time the scheduler continues it](images/usage-limit.png)

- **No retry is spent.** `retries` is for steps that fail on their own account.
- **The session is continued, not restarted**, in the same folder, so work
  already done is not paid for twice.
- **The limit belongs to the account.** Once one item meets it, every other
  agent item in the run waits for the same reset. Shell steps keep running.
- **The wait survives its process.** The session and reset time are stored. If
  the run dies while parked (a crash, a reboot, a closed terminal), the
  scheduler continues it after the reset and logs to `~/.cadence/resume.log`.
  It does not do so for a run you cancelled, a workflow file that changed, or
  a run older than seven days.
- **The reset time comes from the CLI's structured output.** Without one,
  `cadence` tries again every 30 minutes.

```yaml
usage_limit:
  action: wait     # wait (default) or fail
  max_wait: 6h     # default: covers a five-hour window, not a weekly one
```

## Approval

A step marked `approval` does not run until you say so:

```yaml
- id: publish
  needs: [build]
  approval: "Publish this release?"
  approval_timeout: 30m      # optional; without it the run waits until you answer
  run: ./publish.sh
```

The run does everything that does not depend on that step, then stops as
`blocked`; `cadence run` exits with status 3 and nothing is left running.

```sh
cadence approve 12    # a new run reuses what run 12 finished and goes on
cadence reject 12     # or end it
```

- While a run waits, the scheduler does not start another run of that
  workflow.
- Past `approval_timeout` the run is ended as expired, which frees the
  schedule.
- Approving is refused if the workflow file changed since the run stopped.
- A run takes one answer. The approval is inherited by every run that
  continues from it, so an interrupted continuation does not ask again.
- Each step receives `CADENCE_RUN_ID` and `CADENCE_WORKFLOW`.

## The interface

`cadence` with no arguments opens it. It refreshes every second and works
with the keyboard or the mouse; `?` lists every key.

- **Runs**, grouped by day, workflow, harness, state, trigger or origin, with
  a filter and a search. Each run shows where it was started from, its tokens
  and cost, a row per step, and what it is waiting for: your approval and
  until when, or a usage limit and when it continues.
- **Six views of the selected run**: *output*; *activity* (each tool call an
  agent makes, live, with its sub-agents indented); *agents* (the main agent
  and its sub-agents with tokens, tool calls and what they reported); *files*
  (created, modified, deleted, read); *timeline*; and *flow* (the graph).
- **Workflows**, each with its recent outcomes, next scheduled run, policy,
  success rate, average duration and total cost.
- **Header**: succeeded, failed, running, waiting on a limit, waiting for you,
  total cost and tokens, the sandbox in effect, and the scheduler's state.
- **Keys**: `a` / `x` approve or reject the selected run, `s` turns the
  scheduler on or off. On macOS it starts in a Terminal window you can see
  and close; a scheduler installed as a service is stopped with
  `cadence daemon uninstall`.

## Commands, resume and cache

```
cadence                            the interface
cadence run <workflow.yaml>        run now
cadence run <wf> --resume <id>     continue a failed or interrupted run
cadence run <wf> --force           ignore cached results
cadence validate <workflow.yaml>   parse and check without running
cadence runs [workflow]            recent runs
cadence next [--dir DIR]           when each scheduled workflow fires next (tab-separated)
cadence logs <run-id> [step]       what a run produced
cadence tui [run-id]               the interface, opened on one run
cadence approve <run-id>           continue a run that stopped for approval
cadence reject <run-id>            end it instead
cadence daemon [--dir DIR]         the scheduler, in this terminal
cadence daemon install|uninstall   the scheduler as a service
cadence doctor                     sandbox backend and CLI status
cadence cache prune
```

Run history, run folders and logs live under `~/.cadence`, or
`$CADENCE_DATA`.

**Resume** creates a new run that inherits the earlier run's successful steps
and leaves the failed run on record. It refuses if the workflow file changed.
It is step-granular: an interrupted fan-out re-runs in full unless the step
has `cache: always`.

**Cache** keys hash the resolved step, its staged inputs and the workflow
file; `daily` adds the date. Environment values are excluded, so rotating a
credential invalidates nothing.

## Known limits

- **Single machine, single user.** No remote runners.
- **Only agents `cadence` starts are seen.** A session you open yourself in
  the agent CLI is not listed and is not resumed after a limit.
- **Usage-limit handling has been exercised against the Claude CLI's recorded
  output, not yet against a live limit end to end.** On opencode the refusal
  is recognised from its wording, which has not been seen live either.
- **Sub-agents are shown for the Claude backend only.**
- **Continuing a parked run after its process died needs the scheduler
  running.** Without it the run stays interrupted until `--resume`.
- **The machine has to be awake.** A wait that ends during sleep is noticed on
  wake.
- **Agent steps are granted their own CLI's configuration, credential and
  temp directories**, or the process cannot start. An agent step with file tools
  can reach its own CLI state, and agent steps share the CLI's per-user temp
  path. Neither reaches another step's sandbox.
- **File tracking covers a step's own folder.** What a `sandbox: false` step
  does in `cwd`, and files a shell command only reads, are not listed.
- **No memory between runs.** This is a decision, not a gap: see
  [Memory](../README.md#how-it-works) in the README.
- **`{{ .steps.<id>.result }}` is empty for a fan-out step.** Use
  `.steps.<id>.items` and `.item.result`.
