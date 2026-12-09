# Task management design

Status: implemented, with the default flipped to `deferred` and `TodoWrite`
retired in one step (Rollout steps 1, 2, 4 and 5). The measurement (step 3)
was run afterwards rather than before; see the PR that implemented this.
Not done: offering the family to app-server backends under `preload`
(§6) — they are offered no task tools in any mode.

## Summary

klein stops offering a todo tool up front. Task tracking becomes something the
model opts into by loading the tools through `ToolSearch`. Once it has opted in,
klein keeps the current list in front of the model through the situation
message, so the model does not have to re-read or re-send it.

The two halves matter together. Deferring the tools alone would leave klein
where pi is: no native task tracking, the model on its own. The situation
message is what klein adds on top — the harness carries the state, the model
only writes changes.

## Background

### What klein does today

- `TodoWrite` is a core tool: its schema is sent on every request
  (`defaultCoreTools` in `internal/tool/tool_search.go`).
- The `code` and `cad` role prompts tell the model to use it for multi-step
  work, and all three roles list it in `allowed-tools`.
- When the list is non-empty, every user prompt gets the list appended with
  "Use TodoWrite tool to update todos as you progress" (`Agent.Invoke` in
  `internal/app/agent.go`). That text is stored in the conversation history.
- A second family, `TaskCreate` / `TaskUpdate` / `TaskList` / `TaskGet`, is also
  registered. It is deferred, has dependency links, and feeds the REPL status
  line (`Agent.GetTaskSummary`).
- Both managers already implement `domain.ToolStateProvider`, but report only
  counts ("Todo list: 3 items (1 in_progress, 2 pending)").
- Lists are stored per project, while sessions start fresh by default. A list
  left by an earlier session can therefore be injected into a new one. (Read
  from the code; not reproduced.)

### What other harnesses do

| Harness | Tool | Default | State kept by |
|---|---|---|---|
| Claude Code | `TaskCreate` / `TaskUpdate` / `TaskGet` / `TaskList` (was `TodoWrite`) | Off on current models; opt in per session | The harness |
| codex | `update_plan` — whole list per call, returns "Plan updated" | Reported as opt-in since 2026-08 (one blog post; not confirmed in source) | Nobody: an event for the UI only |
| pi | None | Never | A `TODO.md` the model reads and writes |

The reasons given: current models track multi-step work without a list (Claude
Code docs); tool calls spent on bookkeeping cost turns and tokens (one
third-party measurement: about 25% on one task); a list is extra state the
model must keep in sync, which is another thing to get wrong (pi).

These are claims about specific models and single measurements. They justify
changing the default, not removing the capability.

## Goals

- No task-tracking cost — schema, prompt text, or tool calls — in a session
  that does not need it.
- When the model does track tasks, the list stays accurate and visible without
  extra read calls, across iterations and across compaction.
- One task-tracking tool family, not two.
- The user can force it on or off.

Non-goals: planning (`EnterPlanMode` / `ExitPlanMode`), the `/goal` evaluator,
and the `klein claw` scheduler are separate and unchanged.

## Design

### 1. Deferred by default

- Remove `TodoWrite` from `defaultCoreTools`.
- Remove it from the roles' `allowed-tools` / `preload`, and remove the
  sentences in the role prompts that tell the model to use it.
- Remove the "Current Todos" block appended to the user prompt in
  `Agent.Invoke`.

The tools stay registered, so they remain in the deferred catalog. The catalog
hint klein already injects at iteration 0 ("More tools are available — load
them with ToolSearch … Loadable tools: …") is how the model learns they exist.
No new prompt text is added to advertise them.

### 2. Opting in

The model opts in by loading the tools with `ToolSearch`. That is the only
signal; there is no separate "enable" call.

- Loading any tool of the family loads the whole family, so a keyword search
  that happens to match one of them does not leave the model with half a
  toolset.
- A session counts as opted in when the family is loaded **or** this session
  has written to the list. The second condition covers `--continue`: the loaded
  set is in-memory and is empty after a restart, so a resumed session with a
  non-empty list re-loads the family at startup.
- A fresh session never inherits a list. The list becomes session-scoped
  (stored with the session, not with the project), which also removes the
  stale-list case described above.

### 3. State through the situation message

Once a session has opted in, the task manager's `GetToolState()` returns the
current list itself, not just counts:

```
Tasks (2 of 4 done):
  [x] 1 Read the failing test
  [x] 2 Reproduce locally
  [>] 3 Fix the off-by-one in the pager
  [ ] 4 Add a regression test (blocked by 3)
```

`IterationAdvisor` already appends tool state to the situation message on every
iteration. Using that channel gives four properties the user-prompt injection
does not have:

- **Ephemeral.** The situation message is removed after each iteration, so the
  history holds one copy of the list at most, never one per turn.
- **Cache-friendly.** It sits at the end of the request. Tool descriptions and
  the system prompt stay byte-identical, so provider prompt caches keep hitting.
- **Compaction-proof.** The list is rebuilt from the manager's state, not from
  the transcript, so summarising old messages cannot lose it.
- **Silent when unused.** With no opt-in, or an empty list, the provider
  returns "" and nothing is added.

Because the list is always in front of the model, the read tools (`TaskList`,
`TaskGet`) are no longer needed for the model to know where it is. A write
returns a short acknowledgement only.

To bound the cost, the rendered list is capped (for example 20 items, completed
items collapsed into a count once there are more than a few).

### 4. One tool family

Keep the `Task*` family and retire `TodoWrite`.

- It is already deferred, already feeds the REPL status line, and has
  dependency links that subagent fan-out can use.
- Granular updates (`TaskUpdate` one item) are cheaper per call than re-sending
  the whole list, and cannot drop an item by omission.
- With state delivered by the situation message, `TaskList` and `TaskGet` can
  be removed from what the model is offered, leaving two tools.

This is the least certain part of the proposal. The alternative is codex's
shape — one whole-list tool — which costs one call to set up a plan instead of
N. See "Open questions".

### 5. User control

A setting decides how the family is offered:

```toml
[tools]
task_tracking = "deferred"   # default: load via ToolSearch
# "preload"  — offered from the first request, as TodoWrite is today
# "off"      — not registered at all
```

A role or skill can still preload the family by naming it in `preload`. Naming
it in a role's hard `tools` allowlist continues to work as a cap.

### 6. Where this does not apply

- **App-server backends (`codex`, `appserver`).** A thread takes its
  dynamic-tool list once at `thread/start` and there is no `ToolSearch` on that
  path, so "deferred" cannot be honoured. The family is not offered there
  unless the setting is `preload`. codex has its own `update_plan`.
- **Subagents.** A subagent has its own state and its own deferred view; it can
  opt in like any session. Its list is not shared with the parent.
- **`klein claw`.** The gateway keeps continuity in `MEMORY.md` and daily notes.
  It gets the same default (deferred) and no special handling.

### 7. What the user sees

The REPL status line keeps showing the task summary when a list exists. With
the tools off by default, a long task shows no checklist unless the model opts
in. That is an accepted consequence; a user who wants the checklist sets
`task_tracking = "preload"`.

## Comparison with pi

| | pi | This design |
|---|---|---|
| Schema cost when unused | None | None (deferred) |
| Discovery | User tells the agent to use `TODO.md` | Catalog hint lists the tools |
| Who keeps the list current in context | The model re-reads the file | klein, via the situation message |
| Survives compaction | Yes (file) | Yes (manager state) |
| Visible to the user | The file | REPL status line |
| Shared across sessions | Yes | No — session-scoped by choice |

## Measurement before changing the default

The evidence above is about other models and other harnesses. Before the
default flips, run the same tasks with `preload` and `deferred` on each backend
(Anthropic, OpenAI, Gemini) and record:

- tool calls spent on task tracking, and total tool calls;
- input and output tokens, and wall-clock time;
- whether the task was completed, judged the same way in both arms;
- under `deferred`, how often the model opted in on its own.

Use multi-step tasks, since a one-step task cannot show a difference. One run
per cell is not enough to call a result; repeat each at least three times.

## Measurement results (2026-12-09)

Run after implementation, with the prompts as shipped (no role text telling
the model to track tasks in either arm). Two multi-step Go tasks in fixture
modules — calc (5 changes) and inventory (6 changes) — each judged by the
same script (build, vet, tests, and a check per requested change). Three runs
per cell, one-shot mode, Anthropic `claude-sonnet-5-5` and OpenAI
`gpt-6-luna`. No Gemini key was available, so Gemini is unmeasured.

| Backend | Task | Arm | Pass | Task-tool calls | Tool calls | LLM calls | Total tokens | Seconds |
|---|---|---|---|---|---|---|---|---|
| anthropic | calc | preload | 3/3 | 0 | 18 | 8 | 105,873 | 52 |
| anthropic | calc | deferred | 3/3 | 0 | 18 | 8 | 103,183 | 51 |
| anthropic | inv | preload | 3/3 | 0 | 9 | 6 | 51,019 | 20 |
| anthropic | inv | deferred | 3/3 | 0 | 9 | 6 | 53,878 | 22 |
| openai | calc | preload | 3/3 | 0 | 14 | 10 | 56,558 | 29 |
| openai | calc | deferred | 3/3 | 0 | 14 | 8 | 41,980 | 22 |
| openai | inv | preload | 3/3 | 0 | 9 | 6 | 28,033 | 19 |
| openai | inv | deferred | 3/3 | 0 | 8 | 7 | 32,399 | 15 |

Medians per cell. Token totals are summed over every LLM call of the run
(`[run-usage]`).

What it shows:

- Every run completed the task, in both arms.
- **Neither model called a task tool in any run, even when the tools were
  preloaded.** Under `deferred` none opted in either. So on tasks of this size
  the arms differ only by whether two tool schemas are sent.
- Token and time differences between arms are within run-to-run variance
  (OpenAI calc/deferred alone ranged 41k–89k).

What it does not show:

- It does not compare against the old behaviour (`TodoWrite` preloaded *and*
  the role prompts and per-prompt injection telling the model to use it).
  That arm was not run; the nudges were the larger cost the design removes.
- Larger tasks, where tracking might pay off, and Gemini.
- In a separate probe, a model in `deferred` mode called `TaskCreate` by name
  without loading it (the name is in the catalog hint, and deferred tools are
  callable by name). That is allowed by design; it means "opted in" can also
  happen without a ToolSearch call.

## Rollout

1. Render the full list in `GetToolState()` and stop appending it to the user
   prompt. (No behaviour change for which tools are offered.)
2. Add the `task_tracking` setting with `preload` as the default, so nothing
   changes for users yet.
3. Run the measurement.
4. Flip the default to `deferred`, drop the role-prompt instructions, and make
   the list session-scoped.
5. Retire `TodoWrite` (keep the name as an alias for one release if session
   files in the wild still reference it).

## Open questions

- **One whole-list tool or granular tools?** Section 4 picks granular. If the
  measurement shows setup cost (N `TaskCreate` calls) dominating, a single
  `TaskCreate` that accepts several items is a small change that gets most of
  codex's benefit.
- **Should klein ever suggest opting in?** For example a one-line situation
  note after many iterations without a list. Not proposed: it re-introduces the
  nudge this design removes, and there is no evidence yet that it helps.
- **Session-scoped vs project-scoped lists.** Session scope removes stale lists
  but gives up pi's cross-session sharing. A user who wants a durable list can
  still ask for a `TODO.md`; klein does not need a tool for that.

## Sources

- Claude Code Agent SDK, todo tracking: https://code.claude.com/docs/en/agent-sdk/todo-tracking.md
- codex `update_plan`: https://github.com/openai/codex/blob/main/codex-rs/protocol/src/plan_tool.rs
  and `codex-rs/core/src/tools/handlers/plan.rs`
- Mario Zechner, "What I learned building an opinionated and minimal coding agent":
  https://www.mariozechner.at/posts/2025-11-30-pi-coding-agent/
- Armin Ronacher, "Pi": https://lucumr.pocoo.org/2026/1/31/pi.md
