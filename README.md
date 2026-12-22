# cadence

A scheduler and workflow engine for AI agents.

Cron runs a command at a time. `cadence` runs a *graph* of agent steps at a
time: steps declare what they depend on, pass results forward, fan out over
lists, run in parallel under a bound, and each one executes inside its own
OS-enforced jail.

```
cadence run research-funnel.yaml
running research-funnel (sandbox: seatbelt)
  screen               succeeded
  analyse              succeeded (38 items)
  challenge            succeeded (6 items)
  publish              succeeded

run 12 succeeded
```

## Why

Useful agent work is almost never one prompt. The shape that keeps recurring
is this one:

1. a script gathers data, with no model involved,
2. N agents analyse that data in parallel,
3. an adversarial agent tries to break each surviving conclusion, **without
   having seen the first agent's reasoning**,
4. a decision rule fixed in advance is applied to whatever survives.

Step 3 is the hard part, and it is the reason this project exists. Two agents
on the same model looking at the same data agreeing is weak evidence. A
sceptic is only worth running if it genuinely cannot see the conclusion it is
meant to attack. Schedulers that fire one prompt and capture stdout never have
to answer that question. `cadence` answers it with the filesystem.

## Isolation

Every step item gets its own directory tree, created fresh:

```
<run>/<step>/<item>/
    work/      the process working directory
    work/out/  where the step writes results
    meta/      stdout, stderr and metadata, owned by the engine
```

Three things follow from that:

- **A step reads only what it declared.** Downstream steps do not read upstream
  directories. They declare `inputs:`, which the engine materialises inside
  `work/` before the process starts. The sceptic's jail contains `report.md`
  and nothing else, so there is no analyst reasoning to find.
- **The environment is built, not inherited.** A child gets `PATH`, `HOME` and
  a short allowlist, plus whatever the step's `env:` names. A credential
  sitting in your shell does not silently reach every step, and the agent
  CLI's own credentials reach agent steps only. `TMPDIR` points at a directory
  inside the jail, so a step's scratch files are its own.
- **The kernel enforces it.** On macOS through a generated `sandbox-exec`
  profile, on Linux through `bubblewrap` with a fresh mount namespace.

`meta/` is never inside `work/`, so a step cannot read the engine's record of
itself or of anything else.

### When it cannot be enforced

If neither mechanism is available, `cadence` falls back to a `confined`
backend that sets the working directory and the environment and nothing more.
That is a real loss, so it is never silent:

- `cadence doctor` names the active backend and says plainly what it does not do
- the terminal interface shows it on every run
- a workflow can set `require_sandbox: true` and will refuse to run rather than
  degrade

```
$ cadence doctor
sandbox backend: seatbelt
                 isolation is enforced by the kernel
claude CLI:      /usr/local/bin/claude
```

## Install

```bash
git clone https://github.com/hacKarim/cadence.git
cd cadence
go build -o cadence ./cmd/cadence
```

Requires Go 1.24+ and the [Claude CLI](https://github.com/anthropics/claude-code)
on your `PATH` for agent steps.

## A workflow

This is [`examples/research-funnel.yaml`](examples/research-funnel.yaml), the
shape described above: screen deterministically, analyse in parallel, then let
a sceptic attack each surviving case without showing it how that case was
built.

```mermaid
flowchart TB
    cron(["cron: weekdays at 07:00<br/>Europe/Paris · concurrency: skip"]) --> screen

    screen["screen · shell · own jail<br/>./screen.py --limit 40<br/>writes out/candidates.json"]

    screen -- "candidates: 40 items, parsed as json" --> fan

    fan[["for_each<br/>max_parallel: 4 · cache: daily"]]

    subgraph s2 ["analyse · one jail each"]
        direction LR
        a1["analyst 1<br/>sees figures.json"]
        a2["analyst 2<br/>sees figures.json"]
        ax["..."]
        a40["analyst 40<br/>sees figures.json"]
    end

    fan --> a1
    fan --> a2
    fan --> ax
    fan --> a40

    a1 --> gate
    a2 --> gate
    ax --> gate
    a40 --> gate

    gate{"when_item<br/>verdict == under-valued"}

    gate -- "34 do not match" --> dropped(["never run"])
    gate -- "6 survive" --> fan2

    fan2[["for_each<br/>max_parallel: 4"]]

    subgraph s3 ["challenge · one jail each"]
        direction LR
        c1["sceptic 1<br/>jail holds report.md only"]
        cx["..."]
        c6["sceptic 6<br/>jail holds report.md only"]
    end

    fan2 --> c1
    fan2 --> cx
    fan2 --> c6

    c1 --> cond
    cx --> cond
    c6 --> cond

    cond{"if len(challenge.items) > 0"}
    cond -- "no" --> nothing(["run ends, nothing published"])
    cond -- "yes" --> publish

    publish["publish · shell · own jail<br/>./publish.py --count 6"]

    a1 -- "reasoning and figures: unreachable" --x c1

    linkStyle 20 stroke-width:2px,stroke-dasharray:5 5

    classDef shell fill:#1f6feb,stroke:#1f6feb,color:#ffffff
    classDef agent fill:#8250df,stroke:#8250df,color:#ffffff
    classDef ctrl fill:#57606a,stroke:#57606a,color:#ffffff
    classDef dead fill:#afb8c1,stroke:#afb8c1,color:#24292f
    class screen,publish shell
    class a1,a2,ax,a40,c1,cx,c6 agent
    class fan,fan2,gate,cond,cron ctrl
    class dropped,nothing dead
```

The crossed link is the point of the project. `analyst 1` produced the report
that `sceptic 1` is attacking, but the sceptic's jail was built from
`inputs: report.md` alone, so the analyst's reasoning, its `figures.json` and
every sibling jail are unreachable: not by convention, but because
`sandbox-exec` or `bubblewrap` denies the read.

The YAML behind it, lightly abridged:

```yaml
name: research-funnel
schedule: "0 0 7 * * 1-5"      # six fields: second minute hour day month weekday
timezone: Europe/Paris
concurrency: skip
require_sandbox: true

defaults:
  timeout: 20m
  retries: 1
  backoff: { base: 5s, factor: 2, max: 2m }

notify:
  on: [failure]
  slack: ${SLACK_WEBHOOK}

steps:
  - id: screen
    run: ./screen.py --out out/candidates.json
    outputs:
      candidates: { from: file, path: candidates.json, as: json }

  - id: analyse
    needs: [screen]
    for_each: '{{ .steps.screen.outputs.candidates }}'
    max_parallel: 4
    cache: daily
    inputs:
      figures.json: '{{ .item | json }}'
    agent:
      tools: [Read, Write, WebSearch]
      prompt: |
        Read figures.json and analyse {{ .item.ticker }}.
        End your report after a line containing =====REPORT=====
      extract: { after: "=====REPORT=====" }
    outputs:
      verdict: { from: stdout, as: raw, regex: '"verdict":"([a-z-]+)"' }

  - id: challenge
    needs: [analyse]
    for_each: '{{ .steps.analyse.items }}'
    when_item: '{{ eq .item.outputs.verdict "under-valued" }}'
    inputs:
      report.md: '{{ .item.result }}'
    agent:
      tools: [Read]
      prompt: |
        You are the sceptic. Read report.md. Your only job is to find out
        whether its case is wrong. Do not try to be balanced.
    outputs:
      verdict: { from: stdout, as: raw, regex: 'VERDICT=(\w+)' }

  - id: publish
    needs: [challenge]
    if: '{{ gt (len .steps.challenge.items) 0 }}'
    run: ./publish.py --count {{ len .steps.challenge.items }}
```

More in [`examples/`](examples/). They are covered by the test suite, so they
cannot drift away from what the engine actually implements.

## The spec language

A step has exactly one of `run:` (a shell command) or `agent:` (a `claude`
invocation).

| Key | Meaning |
|---|---|
| `needs` | steps that must finish first; also bounds what the step may reference |
| `for_each` | a list to fan out over; each element becomes `.item` |
| `when_item` | run this item only when the condition holds |
| `if` | run this step only when the condition holds |
| `max_parallel` | items in flight for this step |
| `inputs` | files staged into `work/` before the step starts |
| `outputs` | values lifted out of what the step produced |
| `env` | environment entries; `${VAR}` expands from your shell at load time, and the value is a template like any other |
| `allow` | paths outside the jail this step may read and write |
| `cache` | `never` (default), `daily`, or `always` |
| `isolate` | give the step a clean working directory |
| `timeout`, `retries`, `backoff` | applied per item, not per step |
| `on_item_failure` | `continue` (default) or `fail_fast` |

Templates are Go `text/template` with a small fixed helper set: `json`, `trim`,
`lines`, `indent`, `default`, `file`, `sh`. Nothing in it can read the
filesystem or shell out.

**Quote what you put into a command.** A step's result is text from outside
the workflow: an agent's answer, a page, an incoming message. Substituted into
`run:` as it is, a quote or `$( )` in it becomes part of the command. `sh`
turns a value into one literal shell word:

```yaml
run: ./publish.sh --title {{ sh .steps.write.outputs.title }}   # no quotes around it
```

`cadence validate` and `cadence run` warn about a result or item used in
`run:` without it, or with it inside double quotes.

**References are checked before anything runs.** The validator walks each
template and rejects a workflow where a step reads `.steps.<id>` that is not in
its `needs` closure. Without that check, `needs` would be decoration and the
isolation guarantee would rest on convention:

```
$ cadence validate funnel.yaml
step "challenge": agent.prompt: references step "screen", which is not in the
needs closure of "challenge"; add it to needs
```

Outputs are declared, never guessed:

```yaml
outputs:
  candidates: { from: file, path: candidates.json, as: json }
  verdict:    { from: result, as: json, select: "$.verdict" }
  build_id:   { from: stdout, as: raw, regex: 'id=(\d+)' }
```

To hand a downstream step a file rather than its contents, use the `file`
helper with `copy:`:

```yaml
inputs:
  data.json: { copy: '{{ file .steps.screen "candidates.json" }}' }
```

## Running

```
cadence                          the interactive interface
cadence run <workflow.yaml>      run now
cadence run <wf> --resume <id>   resume a failed run
cadence validate <workflow.yaml> parse and check without running
cadence runs [workflow]          recent runs
cadence logs <run-id> [step]     what a run produced
cadence daemon [--dir DIR]       background scheduler
cadence daemon install           run the scheduler as a service, from login on
cadence daemon uninstall         stop the service and remove it
cadence doctor                   sandbox backend and CLI status
cadence cache prune
```

### The interface

`cadence` with no arguments opens a two-pane interface that refreshes every
second. Runs are listed on the left; the selected run's steps and the selected
step's output are on the right. It works with the keyboard or the mouse.

- **Runs tab.** Runs are listed under the day they started, each with its
  start time and duration. The detail pane shows where the run was started
  from, what it used (input, output and cached tokens, cost, harness and
  model) and a row per step with its state, harness, fan-out progress,
  retries, duration, tokens, cost, and a bar for its share of the run's time.
- **Six views of a run.** The lower half of the detail pane switches with
  `v` (or a click on its tabs):
  - *output*: what the selected step printed or answered.
  - *activity*: what an agent step did, as it happens: each tool call with
    its argument, result and duration, what the agent said, and the same for
    every sub-agent, indented. It is shown by itself while an agent is at
    work, and follows the newest line until you scroll away.
  - *agents*: the main agent and the sub-agents it started, with each one's
    type, state, tokens, tool calls, duration, whether it ran in the
    background, and what it reported.
  - *files*: the folder the step ran in, what it may reach outside it, the
    files it created, modified and deleted there, and the files it was
    given. For an agent step it also lists the files its tools read, wrote
    and searched. Files a shell command only reads, or touches outside the
    step's folder, are not traced.
  - *timeline*: every step on one time axis, with a bar per sub-agent under
    the agent step that started it.
  - *flow*: the workflow's graph, stage by stage, each step coloured by its
    state, and which steps each one needs.
- **Filter, group, search.** `f` cycles all, failed, ok and active. `o` groups
  the list by day, workflow, harness, state, trigger or origin, each section
  with its count and success rate. `/` narrows the list to a workflow by name.
- **Origin.** Every run records where it was started: `cadence run` in a
  terminal, `cadence run` in the background (a script, cron), the daemon in a
  terminal, or the daemon as a service.
- **Workflows tab.** Each workflow with a strip of its recent outcomes and the
  time to its next scheduled run. The detail pane shows the schedule, the next
  run, the concurrency and usage-limit policy, the success rate, average
  duration, total cost and tokens, the steps, and the recent runs. `enter`
  jumps to that workflow's runs.
- **Header.** Totals across the history: succeeded, failed, running, waiting
  on a usage limit, total cost and tokens, the sandbox in effect, and whether
  a scheduler is up. A schedule nobody is serving shows as `scheduler off`.
- **Scheduler switch.** `s`, or a click on the scheduler's status, turns the
  scheduler on or off after asking. On macOS it starts in a new Terminal
  window, so it stays something you can see and close; elsewhere, or with
  `CADENCE_SCHEDULER=background`, it starts detached and logs to
  `~/.cadence/daemon.log`. Turning it off cancels the runs it is in the
  middle of. A scheduler installed as a service is not stopped from here,
  because the service manager would start it again: use
  `cadence daemon uninstall`.

Agent steps ask the CLI for its message stream (`--output-format stream-json`),
which is what the activity, agents and timeline views read. Runs made before
that kept only the final answer and show no activity.

`?` lists every key. The selection follows the newest run until you pick an
older one, and then stays on the run you picked as new ones arrive.

### Caching and resume

A step item's cache key hashes the resolved step, the staged inputs and the
workflow file. `cache: daily` folds the date in, which matches the usual
pattern of reusing today's work and redoing it tomorrow. Environment values are
excluded, so rotating a credential does not invalidate everything.

`--resume` creates a *new* run that inherits the earlier one's successful
steps, leaving the failed run on record exactly as it happened. If the workflow
file changed since then it refuses, rather than quietly mixing results from two
different definitions.

Resume is step-granular. A fan-out step that was interrupted with 38 of 40
items finished is re-run in full, because only whole successful steps are
inherited. `cache: always` on that step makes the finished items free on the
second attempt, which is the way to get item-level resume today.

### Usage limits

A subscription has a usage window, and a scheduled workflow will sooner or
later run into the end of one. That is not a failure of the step, so `cadence`
does not treat it as one. When the agent CLI reports that a call was refused
by a usage limit, the item is parked as `waiting` until the window resets and
then carries on:

```
cadence: step "analyse" item 3 parked: five_hour limit reached, resets Tue 19:49 CET; waiting until Tue 19:50 CET
```

- **The wait costs no retry.** `retries` is for steps that fail on their own
  account. A step with `retries: 0` still waits out a limit.
- **The reset time comes from the CLI**, as a timestamp in its structured
  output, with the printed banner as a fallback for older versions. If neither
  says when, `cadence` tries again every 30 minutes.
- **The interrupted session is continued**, not restarted, so the work an
  agent had already done is not paid for twice. If the session cannot be
  continued the step starts afresh, also without spending a retry.
- **The limit belongs to the account, not the step.** Once one item meets it,
  every other agent item in the run waits for the same reset rather than
  calling out to be refused. Shell steps keep running, and parked items give
  up their `max_parallel` slot while they wait.

```yaml
usage_limit:
  action: wait     # wait (default) or fail
  max_wait: 6h     # default; the longest a run will wait in total
```

The default `max_wait` covers a five-hour window and deliberately does not
cover a weekly one: a limit that resets in three days fails the run, with a
message that says so, instead of holding it open for three days. Raise
`max_wait` if that is what you want.

The wait happens inside the running process, and it survives that process.
When an item is parked, the session and the reset time are written to the
database. If the process dies while parked (a crash, a reboot, a closed
terminal), the run is recorded as interrupted, and the scheduler continues it
by itself once the reset has passed: it starts `cadence run --resume <id>`,
which continues the same agent session in the same working folder. Its output
goes to `~/.cadence/resume.log`. The scheduler has to be running for this;
without it, `cadence run --resume <id> <wf>` by hand does the same thing.

The scheduler leaves a parked run alone when you cancelled it yourself, when
the workflow file changed or disappeared since, or when the run is more than
seven days old.

### Running a step outside the sandbox

Some work cannot be hosted by the sandbox: a headless browser, or an agent
that has to work inside its own project with that project's instructions and
hooks. A step can opt out, and can then name the folder it runs in:

```yaml
- id: render
  sandbox: false
  cwd: ~/Code/site          # optional; without it the step runs in its own folder
  run: npm run build
```

Such a step can read and change anything you can. It is always a per-step
choice written in the workflow, never a default: `cadence validate` and
`cadence run` name every step that makes it, the interface shows it in the
files view, and a workflow with `require_sandbox: true` refuses it. The step
still gets the allowlisted environment and its own `out/` folder
(`$CADENCE_OUT`) for results. File changes are tracked in the step's own
folder only, so what it does in `cwd` is not listed.

### Approval

A step marked `approval` does not run until you say so:

```yaml
- id: post
  needs: [render]
  approval: "Publish this release?"   # or just: true
  run: ./post.sh
```

The run does everything that does not depend on that step, then stops as
`blocked`, and `cadence run` exits with status 3. Nothing is left running.

```sh
cadence approve 12    # continue: a new run reuses what run 12 finished
cadence reject 12     # or end it
```

In the interface a waiting run is marked `!`, the header counts the runs that
need you, and `a` or `x` on the selected run approves or rejects it after
asking. While a run of a workflow waits, the scheduler does not start another
run of it: the same question is not asked twice. Approving is refused if the
workflow file changed since the run stopped, because what would run is no
longer what you were asked about.

A question nobody saw should not hold the workflow up for ever. With
`approval_timeout` the run waits that long and is then ended as expired, which
frees the schedule; without it the run waits until you answer:

```yaml
- id: send
  approval: "Send these replies?"
  approval_timeout: 30m
  run: ./send.sh
```

An expired run is closed as `cancelled` with a note starting `approval
expired`, and can no longer be approved. Every step is told its run through
`CADENCE_RUN_ID` and `CADENCE_WORKFLOW`, so a step that keeps its own records
can find out later what became of the run that made them.

### Shared resources

`resources` names things only one step at a time may use, across every
workflow on the machine:

```yaml
- id: post
  resources: [gpu]
  run: ./post.sh
```

A step waits, shown as `waiting` with the holder named, until the resource is
free. A resource held by a process that died is taken over.

### Scheduling

`concurrency` decides what a trigger does while a previous run is still going:
`skip` (the default, and it records a skipped run so the gap is visible),
`queue`, or `allow`. The lock lives in the database, so a manual `cadence run`
and the daemon cannot start the same workflow twice.

Schedules missed while the daemon was down are dropped by default. A week of
downtime should not launch 120 agent runs. `catchup: true` fires once to cover
the gap, never once per missed slot.

`cadence daemon install` registers the scheduler with the operating system: a
launchd agent on macOS, a systemd user service on Linux. It starts at login,
is restarted if it exits, and logs to `~/.cadence/daemon.log`. `--dry-run`
prints the service definition without installing it. The `PATH` in effect when
you install is written into the service, since that is what finds the agent
CLI; reinstall after moving it.

A lock records the process that holds it. If that process is gone, because it
was killed or the machine rebooted under it, the next trigger takes the lock
over and marks the abandoned run as interrupted, so one crash cannot leave a
workflow locked and every later schedule skipped.

## Permissions

Agent steps run without `--dangerously-skip-permissions`. A step that needs to
write says so:

```yaml
agent:
  tools: [Read, Write, Bash]
  elevated_permissions: true
```

An unattended scheduler that silently grants agents full write access is a
footgun, so the default stays restrictive even though it means some workflows
have to ask.

## Known limits

- **Agent credentials must be reachable from inside the jail.** On macOS the
  Claude CLI keeps its login in the keychain and looks it up by user name.
  Agent steps are granted the keychain directory, and every step inherits
  `USER`, so a subscription login works inside a `sandbox-exec` jail. On a
  machine where it does not, put an API key in the step's `env:`.
- **A usage-limit wait outlives its process only with the scheduler on.**
  A parked run whose process died is continued by the scheduler after the
  reset. With the scheduler off it stays interrupted until `--resume`.
- **The machine has to be awake.** Neither the daemon nor a parked run wakes
  a sleeping laptop; a wait that ends during sleep is noticed on wake.
- **Agent steps are granted their CLI's own configuration and temp
  directories.** They have to be, or the process cannot start. This is a
  documented widening: an agent step with file tools can reach its own CLI
  state. It still cannot reach another step's jail.
- **Agent steps share one directory with each other: the CLI's own per-user
  temp path**, which it opens by name and which therefore has to be granted.
  Their jails, scratch directories and outputs are all separate; that one path
  is not. Shell steps are not granted it.
- **`{{ .steps.<id>.result }}` is empty for a fan-out step**, which has many
  results rather than one. Use `{{ .steps.<id>.items }}` and read `.item.result`
  inside a `for_each`.
- `cadence` is single-machine and single-user. No remote runners, no multi
  tenancy.

## Status and roadmap

Shipped, with tests:

- [x] DAG scheduling: `needs`, topological ready set, bounded parallelism
- [x] Fan-out with `for_each`, `max_parallel`, `when_item`, `on_item_failure`
- [x] Conditional steps with `if`
- [x] OS-enforced isolation: `sandbox-exec` on macOS, `bubblewrap` on Linux,
      a reported `confined` fallback, and `require_sandbox` to refuse the fallback
- [x] Declared `inputs` staged into the jail, and an environment that is built
      rather than inherited
- [x] Declared `outputs` from a file, stdout or the agent result, as json or
      raw, with regex capture and JSONPath selection
- [x] Static reference checking: a template that reads a step outside its
      `needs` closure fails validation before anything runs
- [x] Content-addressed step cache, `never` / `daily` / `always`
- [x] `--resume`, inheriting successful steps as a new run
- [x] Cron with timezone, `concurrency: skip`, `catchup`, and a daemon whose
      lock lives in the database, so a manual run cannot race it
- [x] Per-item `timeout`, `retries` and exponential `backoff`
- [x] Usage limits: park until the reset, continue the session, no retry spent
- [x] `daemon install` as a launchd or systemd service, and takeover of a
      lock whose holder has exited
- [x] Slack or Discord webhook notification on run events
- [x] Interactive interface, plus `validate`, `doctor`, `runs`, `logs`,
      `cache prune`
- [x] Shipped examples parsed and validated by the test suite, so they cannot
      drift from the engine

Next, roughly in the order I would build them:

- [ ] **Budgets.** `budget: { usd: 5, minutes: 30 }` for a whole run. The agent
      envelope already carries `total_cost_usd` per call, so the engine can
      stop launching fan-out items once a run has spent its allowance, and say
      what it skipped.
- [ ] **Item-level resume.** Today `--resume` is step-granular, so an
      interrupted 40-item fan-out pays for all 40 again unless it was cached.
      Inheriting finished items individually is the fix.
- [ ] **Pause for input.** A step that parks the run and waits on a person:
      `cadence inbox` to see what is blocked, `cadence inbox reply <run> <step>`
      to unblock it. Approval gates are the obvious use, and a scheduled
      workflow that needs a decision currently has to fail instead.
- [ ] **Run reports.** `cadence report <run-id> -o report.md`: the graph, each
      step's duration and cost, the outputs, and the failures, as one file fit
      to paste into a pull request or an issue.
- [ ] **Pinned verifiers.** Mark a step as the judge, and hash-pin its spec and
      its inputs at load time, so nothing upstream can rewrite the thing that
      scores it. The jail already stops a step reading the verifier; this stops
      it rewriting one.
- [ ] **Best-of-N.** `strategy: { best_of: 5, score: <step> }`: run N variants
      of a step in N jails and keep whichever a scorer ranks highest. The
      fan-out machinery already does the hard part.
- [ ] **Memory that outlives the run.** A small append-only store, kept in git,
      that a workflow reads at the start and writes at the end, each entry
      carrying the run that produced it. A daily workflow should be able to
      stop repeating yesterday's mistake.
- [ ] **A second agent backend.** `agent: { backend: codex }`. The runner
      interface is already an interface; what is missing is a second envelope
      parser and a second set of sandbox support paths.
- [ ] **A container backend.** A third sandbox beside seatbelt and bubblewrap,
      for disposable containers and for hosts where neither is available.
- [ ] **`cadence-mcp`.** An MCP server over run history, step outputs and logs,
      so the agent you are already talking to can ask what the scheduler did
      overnight.
- [ ] **`doctor --probe`.** One real agent call per configured backend, so
      `doctor` proves the credentials work instead of proving the binary exists.

Several of those are adapted from [kapso](https://github.com/Leeroo-AI/kapso),
which solves a different problem (searching a tree of ML experiments) but has
good answers for budgets, pausing on human input, and keeping what a run
learned.

## Development

```bash
go test ./...                          # unit tests, no network, no model calls
go test -tags integration ./...        # also exercises the real sandbox
```

The engine depends only on a `Runner` interface, so the whole execution model
is tested against a fake with scripted latency and failures. The isolation
guarantee has tests at both levels: one asserts a staged jail contains exactly
the declared files, and a tagged integration test asserts the kernel actually
refuses a write outside the jail and a read of a sibling step's output.

## License

MIT. See [LICENSE](LICENSE).
