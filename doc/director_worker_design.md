# Director / worker design

Status: all three phases are implemented.

## Summary

One session, two models. The **director** is the session's backend (codex
app-server, say). The **worker** is a subagent that klein runs on a different
LLM, such as a local model behind an OpenAI-compatible server. The director
hands work over with `Task` and gets back a short report, so file dumps and tool
output stay in the worker's context.

The worker is read-only unless the director grants paths for that one task.
klein records what a granted task changed, and the director reads the diff and
then accepts or reverts it.

The goal is a clean director thread. Better results or speed are not goals.

## Topology

```
 your machine                                                  LLM host
┌──────────────────────────────────────────────────────────┐  ┌───────────┐
│ codex app-server (director)                              │  │           │
│    │ Task / TaskDiff / TaskResolve (dynamic tools)       │  │           │
│    ▼                                                     │  │           │
│ klein ── worker ReAct loop ── /v1/responses ─────────────┼──► inference │
│    │          │                                          │  │           │
│    │          └─ write guard ─► Read/Grep/Edit ─► workdir│  │           │
│    └─ MCP connections (one set, used by both)            │  │           │
└──────────────────────────────────────────────────────────┘  └───────────┘
```

The LLM host only produces tokens. The worker's loop and all of its tools run in
the klein process, so **no shared filesystem is needed**: the working directory
is klein's working directory, under temp or anywhere else. File contents the
worker reads do travel to the LLM host as prompt text.

## What exists and what is missing

| Need | Today |
|---|---|
| Worker loop with its own history | `runSubagent` does this |
| Worker on another LLM | Missing. It always uses `a.llmClient`, which under codex is a stub that cannot chat |
| Director can delegate | Missing. codex is offered memory, schedule and proxied MCP tools, not `Task` |
| Long blocking tool call | Works. codex waits for a dynamic tool with no timeout |
| One MCP connection for both | Works for servers in `appserver.proxy_mcp_servers`. Otherwise codex starts its own copy |
| Write permission from the director | Missing. A foreground subagent that hits an approval ends with an error |
| Review and undo | Missing |
| Ctrl+C stops the worker | Missing. The call runs on the connection's context, not the turn's |
| Small context windows | Missing. The openai client assumes 128k and leaves compaction to the server |

## Configuration

```toml
[llm]                             # the director
backend = "codex"
model   = "gpt-6.2-astra"

[profiles.strata]                 # same fields as [llm]
backend        = "openai"
model          = "qwen4-35b-a3b"
base_url       = "http://gpu-box.local:8080/v1"
context_window = 32768            # new field; match the server's setting
vision         = false

[subagent]
profile          = "strata"       # omit: subagents use [llm], as today
max_parallel     = 1
report_max_chars = 4000
mcp_tools        = ["godevmcp:*"] # MCP tools trusted without a per-task grant

[appserver]                       # already applies to codex too
proxy_mcp_servers = ["*"]
defer_mcp_tools   = true
```

- A profile is an `LLMSettings`, built by `client.NewLLMClient`. Key isolation
  for `base_url` therefore holds, and `validateAPIKey` runs on it at startup.
- `[subagent]` is independent of the director's type. An `openai` or `anthropic`
  session gets a local worker through the same setting.
- With `backend = "codex"` and no `subagent.profile`, `Task` is not offered,
  because there is no model to run it.
- A profile naming `codex` or `appserver` is rejected in this version.

## Delegation

### Tools offered to the director

| Tool | Arguments | Returns |
|---|---|---|
| `Task` | `subagent_type`, `prompt`, `write_paths?`, `mcp_tools?`, `bash?`, `resume?` | Report, run id, files changed, requests denied |
| `TaskDiff` | `run_id`, `path?`, `offset?` | Unified diff, paged |
| `TaskResolve` | `run_id`, `decision` (`accept` / `revert`), `paths?` | What was kept or restored |

`resume` continues an earlier run with its history intact. It is how the director
answers a permission request or sends work back, without the worker re-reading
everything. klein keeps the last 8 runs, and any with unreviewed changes. Grants do
not carry over to a resumed run.

`run_in_background` is not offered to an app-server director at first: a detached
run outlives the turn that would review it.

### What reaches the director's thread

- The worker's final text, capped at `report_max_chars`. Anything longer is
  saved by klein to a file the report names: in the project's `tool_results/`, or a
  temporary directory in one-shot mode.
- A footer written by klein, not the worker: files changed with line counts, and
  calls that were denied. The director never relies on the worker's own account
  of what it touched.
- Nothing else. Worker progress goes to the terminal as `[agent:…]` lines.

### Telling the session to direct

When a worker is configured, klein appends `internal/app/director.md` to the
session's role prompt. It tells the model to delegate broad reading and
searching, brief the worker fully, grant the narrowest paths, and check claims
that matter against the diff or the cited `file:line`. klein's own loop also gets
`Task`, `TaskDiff` and `TaskResolve` up front instead of behind `ToolSearch`.

codex needs one more thing. After klein's instructions it adds a message of its
own: earlier instructions to delegate no longer apply, and sub-agents need an
explicit request. That is about codex's sub-agents, but the model applied it to
`Task` as well and did broad searches itself, however the prompt was worded. klein
replaces the message for its own threads through codex's
`features.multi_agent_v2.multi_agent_mode_hint_text`. The replacement allows
`Task` and keeps the rule for codex's own sub-agents, which run on the session's
model. `~/.codex/config.toml` is not changed, but a hint set there is overridden
in these sessions.

This was a `director` role at first. A session has one role, so it could not be
combined with `code` or `cad`, and forgetting `-r director` left the worker
unused. It is left out where the session cannot delegate: a role or
`--allowed-tools` list without `Task`, and a codex process shared between
sessions (`klein claw`, `--serve`).

This part is persuasion. codex keeps its own shell and can still read files
itself. Its `shell_tool` feature can be turned off, but then the director cannot
run tests either, so it stays on.

## Write permission

A guard wraps the worker's tools, in the same position as `PlanModeGuard`. It
denies by default:

| Call | Rule |
|---|---|
| `Read`, `LS`, `Glob`, `Grep`, web reads | Allowed |
| `Write`, `Edit`, `MultiEdit` | Every path must match `write_paths` |
| MCP tool with `readOnlyHint: true` | Allowed |
| Any other MCP tool | Must be in `subagent.mcp_tools` or the task's `mcp_tools` |
| `Bash` | Only with `bash: true` on the task, and then in a sandbox |
| Everything else (`Task`, schedules, memory writes, …) | Not offered |

- **`write_paths`** holds files or `dir/**`, relative to the working directory.
  Paths are compared after symlinks are resolved, as the filesystem tools do.
  The existing directory allowlist and blacklist still apply.
- **`.git`, `.klein`, `.claude`, `.agents` and `.codex`** need an exact file path.
  A wildcard never covers them, since they control what agents may do.
- **MCP is stricter here than in the main loop.** There, a tool with no
  annotations runs unasked. For a worker that would be an unguarded way to write
  files, such as a "save model" tool that never declares itself.
- **An agent's own tool list comes first.** No list can name MCP tools, so one
  that includes `ToolSearch` (`explore`, `plan`), or that is only a preload
  (`code`), leaves MCP tools to the guard. Any other `tools:` list is a cap, and
  so is `--allowed-tools`.
- **`Bash` needs an OS sandbox because a grant cannot bind it.** `make`, `go run`
  and `npm install` are on the default allowlist and write wherever they like.
  See [Sandboxed commands](#sandboxed-commands).

### A denied call does not pause the run

The worker gets an error naming the path and is told to finish what it can. The
denial appears in the footer, and the director either resumes the run with a
wider grant or declines. Asking mid-run would put every small decision back into
the thread we are trying to keep clean.

### The director cannot grant more than it has

| Director's codex sandbox | A task with `write_paths` |
|---|---|
| `workspace-write` (klein's default), `danger-full-access` | Runs; klein prints the grant |
| `read-only`, interactive | klein asks you once per task |
| `read-only`, headless | Refused |

When klein's own loop is the director, it asks for a grant as it would for the
director's own `Write`, unless a permission rule already allows it. The same goes
for an app-server that works through klein's workspace tools (a dialed one, say).

Deny rules in `permissions.json` still win over any grant.

## Sandboxed commands

`internal/sandbox` runs a worker's `Bash` under Seatbelt (macOS) or bubblewrap
(Linux). Elsewhere, or where the sandbox does not start, a task with `bash: true`
is refused.

| | Inside the sandbox |
|---|---|
| Writes | Only a scratch directory, removed when klein exits. Never the working directory, even at a granted path. On Linux `/tmp`, `/run` and `/dev/shm` also accept writes, but each command gets its own empty ones that vanish with it |
| Reads | System files, the working directory, language toolchains under home. `~` is a scratch directory, with links to the installed packages' source (`~/.cargo/registry`, `~/go/pkg/mod`, …), which `Read`, `LS`, `Glob` and `Grep` can open too. No other file in home, in temp directories or on other volumes |
| Network | None. On macOS that includes localhost, so tests that open a port fail |
| Environment | A short list of variables. API keys are not passed |
| Processes | Everything a command started is killed when it ends |

The first design made granted paths writable too. That would break review: a
command can change any number of files, so klein would have to snapshot whole
trees before each one or let the diff miss some. Commands exist here to build and
test. Files are changed with `Edit`.

- Build caches go to the scratch directory, so the first build in a session is a
  cold one. Module downloads are off; dependencies must already be on disk.
- `Read` refuses files such as `.env`. A command in the working directory can read
  them, and its output goes to the worker's LLM. That is why `bash` is per task.

## Review

Before a run first writes a file, the guard saves its previous contents. Those
snapshots are the run's **change set**. It works without git, which matters for a
temp directory.

1. `Task` returns with "3 files changed, unreviewed".
2. The director calls `TaskDiff`.
3. It calls `TaskResolve` with `accept` or `revert`, or resumes the run with
   corrections, which extends the same change set.

klein enforces two things:

- `accept` is refused for a file whose current diff has not been read.
- A new `Task` with `write_paths` is refused while another run's change set is
  open. Read-only tasks are unaffected.

`revert` skips any file that changed after the worker's last write, and says so.
If a turn ends with an open change set, klein lists the files to the user.

MCP calls are outside the change set: klein cannot see what a server wrote. The
report names every call that did not declare itself read-only.

klein can make the director look at the diff. It cannot make the director judge
it well.

Snapshots live in memory, so quitting klein with an open change set leaves the
edits in place with no undo.

## MCP

Both sides must use klein's connection. For a stateful server (an open model, a
browser), a second copy would mean the worker edits one document while the
director inspects another. At startup klein warns when `subagent.profile` is set
and an enabled stdio server is not proxied.

`defer_mcp_tools` keeps the proxied schemas out of the director's thread until it
searches for one.

## Implementation notes

- **Handing `Task` to the backend.** The agent is built before the backend starts,
  so `EnsureBackendProcess` gains a list of tool managers from the agent. They
  are advertised, never deferred. Tool descriptions are fixed when the runner is
  created, so agents from `--plugin` are missing from the listing but can
  still be called by name.
- **Cancellation.** The app layer keeps the current turn's context, and a
  delegated run is canceled by either that or the connection's. Without this,
  Ctrl+C would leave a worker editing files.
- **Parallelism.** `max_parallel` is a semaphore, and tasks beyond it wait
  their turn. `pkg/agentserver` answers tool calls and approvals off the
  JSON-RPC client's 4 request workers, so waiting tasks do not hold up an
  approval prompt. The limit of 3 keeps review manageable; it is not technical.
- **Context window.** With `context_window` set, the openai client reports it and
  stops claiming server-side compaction. `estimateContextWindow` must ask the
  client instead of matching on its type name.
- **Large tool results.** Subagents do not offload them today. The worker needs
  this more than the main loop does.
- **Approvals.** Worker runs skip the ReAct approval step, since the guard has
  already decided.

## Phases

1. **Read-only worker.** Profiles, `[subagent]`, `context_window`, `Task` for
   app-server directors, the guard with no grants, report cap, cancellation, the
   director prompt. This alone delivers the clean thread.
2. **Grants and review.** `write_paths`, `mcp_tools`, `resume`, change sets,
   `TaskDiff`, `TaskResolve`.
3. **Sandboxed `Bash`.** Seatbelt on macOS, bubblewrap on Linux, writable only at
   a scratch directory. Lets the worker run tests.

Not planned yet: `klein claw` and `--serve`. They share one runner between
sessions, so a delegated call must first be routed by thread id. Also later: an
app-server as the worker, and a profile per agent definition.

## Tests

- Guard: property test that no call outside the grant changes a file, covering
  `..`, symlinks, `MultiEdit` batches with one bad path, and control directories.
- MCP: an unannotated tool is denied, then allowed by each of the two lists.
- Change sets: revert restores contents and removes created files; revert skips a
  file edited afterwards; accept is refused before `TaskDiff`.
- Cancellation: ending the turn stops a worker blocked in a model call.
- End to end: a real codex director with a stub `/v1/responses` server as the
  worker. Assert that the contents of a file the worker read never appear in the
  director's thread.

## Checked, and still open

Read in the source: klein at `7091760`, and a codex checkout from 2026-11-12. The
installed codex is 0.179.0 and may differ from that checkout.

Tried with codex 0.179.0 as the director and a local Qwen4 35B as the worker:
delegation, streaming tool calls over `/v1/responses`, and the report coming back.
The director then checked the cited line itself. A delegated call that took 10m50s
came back intact. In a four-file rename with one file left out of the grant, the
worker was denied once, did not retry, and reported the missing edit. The director
resumed it with that path, read the diff, accepted, and ran the build.

Still to try: how the LLM server fails when the context overflows.
