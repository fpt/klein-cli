# klein-cli Configuration Reference

All configuration mechanisms in one place — CLI flags, settings files, permission rules, SKILL.md frontmatter, and environment variables.

---

## Table of Contents

1. [CLI Flags](#1-cli-flags)
2. [Settings TOML](#2-settings-toml)
3. [Permission Rules](#3-permission-rules)
4. [Roles and Skills](#4-roles-and-skills)
5. [Gateway Configuration](#5-gateway-configuration)
6. [Environment Variables](#6-environment-variables)
7. [User Data Directories](#7-user-data-directories)

---

## 1. CLI Flags

```
go run klein/main.go [flags] [prompt]
```

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-b`, `--backend` | string | `""` | LLM backend: `openai`, `anthropic`, `gemini`, `codex`, `appserver` |
| `-m`, `--model` | string | `""` | Model name (overrides settings file) |
| `-r`, `--role` | string | `"code"` | Role (startup prompt) to open the session with: `code`, `cad`, `claw`, `game`, `review`, or any startup-capable agent (`explore`, `plan`, `general-purpose`). Naming a *skill* is rejected — see [§4](#4-roles-and-skills) |
| `--workdir` | string | `"."` | Working directory for all file operations |
| `--settings` | string | `""` | Path to a settings file (see [§2](#2-settings-toml)). Parsed as TOML whatever the file is named — the extension carries no meaning, and a `.json` passed here fails to parse rather than falling back. |
| `--allowed-tools` | string | `""` | Comma-separated tool names, overrides skill's `allowed-tools` |
| `--skills` | string | — | Directory of `<name>/SKILL.md` definitions to load, above every entry in the ladder of [§4](#4-roles-and-skills). Repeatable; later flags win. Skills only — a role cannot be introduced this way. A path that is not a directory is an error, not a silent no-op |
| `--no-context` | bool | `false` | Open the session with no inherited context: no `AGENTS.md`/`CLAUDE.md` from the working directory, no Claude Code history import from `.claude`, no project `MEMORY.md` from `~/.klein`. Session restore is separate — that is `--continue`, already off by default |
| `-f` | string | `""` | File of multi-turn prompts separated by `---` |
| `-v`, `--verbose` | bool | `false` | Enable debug-level logging |
| `--auto-approve` | bool | `false` | Approve routine work without asking, for this session. See [Auto-approve](#auto-approve) |
| `-c`, `--continue` | bool | `false` | Resume this project's most recently used session. Without it, interactive mode starts a **fresh** session (see [§7](#7-user-data-directories)) |
| `-l`, `--log` | bool | `false` | Print conversation history and exit (implies `--continue` — the history it prints is the session `--continue` would resume) |
| `--serve` | bool | `false` | Start Connect-gRPC server (for gateway) |
| `--serve-addr` | string | `":50051"` | Listen address for Connect server |
| `--sessions-dir` | string | `""` | Directory for session persistence (default: `<base_dir>/sessions/`) |
| `--memory-dir` | string | `""` | Directory for `MemorySearch`/`MemoryGet` tools (default: `<base_dir>/memory/`) |
| `--schedules-file` | string | `""` | Schedule store for the `Schedule*` tools (default: `<base_dir>/schedules.json`) |

---

## 2. Settings TOML

Settings are loaded from the first file found in order:

1. Path given by `--settings` flag
2. `{workingDir}/.agents/settings.toml`
3. `$HOME/.klein/settings.toml`

A `settings.json` from an older klein is **not** read. klein warns once when it
finds one instead of silently scaffolding a default over your configuration, but
porting it is manual — the shapes below are what it should become.

Only the `[mcp.*]` tables are ever written by klein (`klein mcp add/remove`), and
that edit splices the file in place: comments, ordering and spacing everywhere
else survive it.

### Full structure

```toml
base_dir = "~/.klein"        # top-level keys first — anything after a
                             # [table] header belongs to that table

[llm]      # …
[mcp.NAME] # one table per MCP server
[agent]    # …
[bash]     # …
[tools]    # …
[claw]     # gateway; see §5
```

> **TOML ordering gotcha.** Bare keys like `base_dir` must appear *before* the
> first `[table]` header. After `[llm]`, every key belongs to `llm` until the
> next header — so a `base_dir` written at the bottom of the file silently
> becomes `llm.base_dir` and is ignored.

### `base_dir` — shared state root

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `base_dir` | string | `~/.klein` | Root for shared per-user state — `sessions/`, `memory/`, `schedules.json`. Env-expanded. Used by both the CLI (serve mode) and `klein claw`. Point `--settings` at a file with a different `base_dir` to run a fully isolated gateway instance (see [§5](#5-gateway-configuration-klein-claw)). |

### `claw` — gateway configuration

The `claw` object configures the `klein claw` gateway; see
[§5](#5-gateway-configuration-klein-claw).

### `llm` — LLM backend settings

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `backend` | string | `"openai"` | Backend: `openai`, `anthropic`, `gemini`, `codex`, `appserver` |
| `model` | string | *(backend-specific)* | Model name |
| `base_url` | string | *(provider API)* | API endpoint for `openai`, `anthropic`, `gemini` — e.g. a local OpenAI-compatible server. Never sent the provider's own key (see below) |
| `api_key_env` | string | — | **Name** of the environment variable holding the API key (not the key itself) |
| `vision` | bool | `true` | `false` declares the model text-only: images (tool screenshots, pasted pictures) are replaced by a note saying they were omitted, instead of being sent to a server that rejects them |
| `thinking` | bool | `true` | Enable thinking mode when model supports it |
| `max_tokens` | int | `0` | Max response tokens; `0` = model default |
| `context_window` | int | `0` | Context size in tokens. Set it for a server whose model klein does not know: klein then compacts the conversation itself before it overflows. `0` = klein's own value for the backend |

**Local / OpenAI-compatible servers.** `openai` names the protocol, not the
vendor: llama.cpp, vLLM and similar servers that speak the Chat Completions /
Responses API work with it. (`appserver` is something else — a whole-agent
server speaking the codex app-server JSON-RPC protocol.)

```toml
[llm]
backend     = "openai"
model       = "local-model"
base_url    = "http://localhost:8080/v1"
api_key_env = "LOCAL_LLM_API_KEY"   # omit for a server without auth
vision      = false                 # only if the server cannot read images
```

A `base_url` from settings marks the endpoint *isolated*: klein never reads
the provider's ambient credentials for it (`OPENAI_API_KEY`, `OPENAI_ADMIN_KEY`,
`OPENAI_ORG_ID`, `OPENAI_PROJECT_ID`, `OPENAI_CUSTOM_HEADERS`,
`ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, ...), so a real key in your
environment cannot leak to the server. The only key sent is the one in the
variable `api_key_env` names; without it, none (`gemini` refuses to start
instead, since its SDK would fall back to `GEMINI_API_KEY`). A named variable
that is unset is a startup error. Without `base_url`, `api_key_env` just
replaces the provider's default key variable, and `$OPENAI_BASE_URL` keeps
working as before. A `-b` flag resets the whole `[llm]` block, `base_url`
and `api_key_env` included.

**Default model per backend:**

| Backend | Default model | Default base_url |
|---------|--------------|-----------------|
| `anthropic` | `claude-sonnet-5-5` | *(Anthropic API)* |
| `openai` | `gpt-6-luna` | *(OpenAI API)* |
| `gemini` | `gemini-4-carbon` | *(Google API)* |
| `codex` | *(codex-owned)* | *(codex app-server)* |
| `appserver` | *(server-owned)* | *(the app-server)* |

### `codex` — codex app-server backend

Used only when `llm.backend == "codex"`. Codex is a **whole-agent** backend: it
runs its own reasoning + tool loop (shell, `apply_patch`, and MCP servers). klein
routes each conversation turn to a codex thread and takes back the final answer,
while still providing the frontend (repl/claw), memory-context injection,
session↔thread mapping, and run-logs. Requires the **`codex` binary on `PATH`**
(auth/model come from the codex CLI's own config; `llm.model`/`llm.effort` map
onto the thread when set). klein's configured external MCP servers are passed
through to codex, and klein's **native tools (memory + schedule) are registered
with codex as experimental `dynamicTools`** — codex calls back to klein
in-process over the app-server JSON-RPC connection, hitting the same live tool
managers (so a codex turn can read/curate memory and manage schedules). This
needs a codex build with `dynamicTools`/`experimentalApi` support.

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `codex_path` | string | `codex` (PATH) | Path to the codex binary |
| `approval_policy` | string | *(mode-dependent)* | `never` / `on-request` / `untrusted` / `granular`. **Default depends on the surface**: the interactive repl (`klein claw repl`, `klein -b codex`) uses `on-request` and prompts you (y/N) before codex runs a command or edits files; headless surfaces (the `klein claw` gateway, `--serve`, one-shot) use `never` and auto-approve since no one is present. Set this explicitly to override the mode default. |
| `sandbox_mode` | string | `workspace-write` | `read-only` / `workspace-write` / `danger-full-access` |

```toml
[llm]
backend = "codex"
model   = "gpt-6-luna"
effort  = "medium"

[codex]
sandbox_mode = "workspace-write"
```

### `appserver` — generic app-server backend

Used only when `llm.backend == "appserver"`. Like codex, such an agent is a
**whole-agent** backend driven over the same app-server JSON-RPC protocol
(`pkg/agentserver` serves both): klein routes each turn to a thread on the
server and takes back the final answer, while klein keeps the frontend,
memory-context injection, and session↔thread mapping.

`appserver` names a **protocol, not a program**. Any local agent implementing the
subset klein uses — `initialize` with the `experimentalApi` capability,
`thread/start`, `turn/start`, and `dynamicTools` — can be plugged in. Because
there is no single "the" app-server binary, **`appserver.command` is required**;
klein does not guess a default and will refuse to start without it. (The one
alternative is `appserver.address`, which dials a server somebody else started —
see [below](#reaching-a-server-on-another-machine).) The reference
implementation is [rs-gallium](https://github.com/fpt/rs-gallium), whose binary is
`gallium`.

> **On the name.** This backend was called `acp` until 2026-07-25. That was
> wrong: "ACP" also names the [agentclientprotocol.com](https://agentclientprotocol.com)
> standard (`session/new`, `session/prompt`, `session/update`), which klein does
> **not** speak and which rs-gallium has ruled out
> ([fpt/rs-gallium#15](https://github.com/fpt/rs-gallium/issues/15), reaffirmed in
> [#13](https://github.com/fpt/rs-gallium/issues/13)). What klein speaks is the
> **codex-app-server** protocol, hence the name. `"backend": "acp"` is now
> rejected at startup with a message pointing here — rename it and the `acp`
> settings block to `appserver`.

The server owns its own model and credentials — it reads `MODEL_PATH` (a local
GGUF) or `OPENAI_API_KEY` from the environment it is spawned in, so `llm.model` is
optional. klein's native tools (memory + schedule) are registered as
`dynamicTools` exactly as for codex, and the server calls back in-process over the
same connection. klein's external MCP servers are passed through; the server's own
`read`/`glob`/`grep`/`write`/`edit`/`bash` tools cover filesystem and shell.

Two differences from codex worth knowing:

- **No sandbox.** `codex.sandbox_mode` has no equivalent here, so
  `approval_policy` is the only gate on filesystem and shell mutations.
- **No login.** Such a server has nothing to authenticate against beyond the API
  key or model path in its own environment.

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `command` | string | *(none — **required**, unless `address` is set)* | The app-server binary, e.g. `gallium` or an absolute path |
| `address` | string | *(none)* | `host:port` of an app-server **already running** — klein dials it instead of spawning one. Mutually exclusive with `command`/`args`/`env`. See [Reaching a server on another machine](#reaching-a-server-on-another-machine) |
| `args` | string[] | `["app-server"]` | Subcommand that puts the binary into app-server mode |
| `env` | object | — | Environment variables `{ "KEY": "VAL" }` passed to the server. See below. |
| `workspace_tools` | bool | *(on when dialing, off when spawning)* | Offer klein's own `Read`/`Write`/`Edit`/`MultiEdit`/`LS`/`Glob`/`Grep`/`Bash` to the server as dynamic tools, so they run **here**. See [Whose tools run](#whose-tools-run) |
| `approval_policy` | string | *(mode-dependent)* | `never` / `on-request`. Same mode defaults as codex: the interactive repl prompts you (y/N) before the server writes a file or runs a command; headless surfaces auto-approve. Set explicitly to override. |
| `proxy_mcp_servers` | string[] | `[]` | Names of `[mcp.<name>]` servers whose tools klein offers the app-server as dynamic tools, so the MCP server runs **here**. `["*"]` selects all. See [Reaching an MCP server from a remote app-server](#reaching-an-mcp-server-from-a-remote-app-server) |
| `defer_mcp_tools` | bool | `false` | Register the proxied MCP tools without advertising them, so they cost no schema budget until the server's own discovery tool surfaces one. Applies to the `codex` backend too — like `proxy_mcp_servers`, it is read from this block whichever of the two backends is in use. Requires server support — see the section below. |

> `config` is **deprecated** and undocumented here — it still parses and still
> works, and setting it logs a warning naming its replacement. Use `env`, or hand
> the file to the server itself via `args`.

#### Configuring the server

An app-server is configured **entirely by environment variables**, which keeps
klein in control of what reaches the child. `appserver.env` is a sub-table of
whatever the server reads:

```toml
[llm]
backend = "appserver"

[appserver]
command         = "../rs-gallium/target/release/gallium"
approval_policy = "on-request"

# Passed to the child verbatim
[appserver.env]
MODEL_PATH         = "/models/qwen3.6.gguf"
GALLIUM_CPU_MOE    = "1"
GALLIUM_GPU_LAYERS = "20"
```

klein does **not** validate these keys, and that is deliberate: `appserver` names
a protocol, not a program, so klein is not the authority on any one server's
option set — which is what lets a server option klein has never heard of work the
day the server ships it. The cost is that a typo is silently ignored rather than
rejected. Values here override the ambient shell; anything not named is inherited.

Nor are values resolved: a relative path in `env` is left exactly as written, and
the server will read it relative to **its own working directory**, not to your
settings file.

If the server reads a config file of its own, `args` hands it over directly —
usually the better option, since the server then resolves its own keys and its
own relative paths, and klein is not in the middle:

```toml
[appserver]
command = "gallium"
args    = ["app-server", "--config", "../rs-gallium/configs/qwen3.6-cuda-12gb.toml"]
```

Without any of this, the server simply inherits klein's environment:

```toml
[llm]
backend = "appserver"

[appserver]
command         = "gallium"
approval_policy = "on-request"
```

#### Whose tools run

Whether the agent's hands are on klein's machine or on the server's follows how
the server is reached, because the server behaves differently in the two cases.

**Dialed (`address`): klein's tools, and only klein's.** A listening rs-gallium
lends no filesystem or shell tools at all. That is a privilege decision, not a
setting: its built-ins would run as the user *gallium* was started as, the socket
carries no authentication or identity, and a server that handed a connecting
client a `Bash` with someone else's rights could not be reasoned about by any
approval policy. Loopback is no exception — same machine is not the same user. So
klein registers `Read`, `Write`, `Edit`, `MultiEdit`, `LS`, `Glob`, `Grep` and
`Bash` as dynamic tools on every thread, and they run in klein's process against
klein's working directory. This is the default when `address` is set; setting
`workspace_tools = false` alongside it is refused at startup, because nothing on
the other end would cover for it.

```bash
# on the GPU box — nothing to configure but the address
gallium app-server --listen 127.0.0.1:47821 --config configs/qwen3.8.toml
```

```toml
# on your laptop
[appserver]
address         = "127.0.0.1:47821"
approval_policy = "on-request"
```

The model then reasons on the GPU box while every read, write and command happens
where you are.

**Spawned (`command`): the server's own tools, unless you say otherwise.** That
server is klein's child, running with klein's privileges, and its tools already
act on the right machine. `workspace_tools = true` substitutes klein's for them —
a server resolving a call to the first exact name match runs klein's `Read` in
place of the one it shipped with. Worth doing when klein's boundaries are the
ones that should apply; otherwise it only moves the work.

Either way, what klein's tools bring with them:

- **klein's boundaries.** The working-directory allowlist, the blacklist of
  secrets, and read-before-write are enforced here, whatever the server would
  have allowed. `Glob` and `Grep` are bounded by the same allowlist as `Read` —
  searching is reading.
- **Approvals.** With the server holding the tools, it asks permission and klein
  answers. With klein holding them, nobody would ask — so klein prompts for
  itself before `Write`/`Edit`/`MultiEdit`/`Bash`, on the same `approval_policy`,
  and `auto_approve_commands` still answers for the commands it covers.
  Read-only tools are not prompted, matching klein's own loop.
- **Your files.** A remote agent edits the checkout on your laptop rather than
  one on the GPU box.

It applies to the `appserver` backend only. codex brings its own shell and
`apply_patch`, which klein has no business shadowing.

**MCP servers do not reach a dialed backend at all.** klein passes `[mcp.*]`
servers to the server as configuration. A server klein *spawned* launches them —
on klein's own machine, which is what you want. A **dialed** rs-gallium ignores
them and logs that it did: a stdio MCP server is a command line, and running one
named by whoever reached the port would be arbitrary code execution on the
server's host. So on a dialed backend those tools are simply absent — installing
them on the backend's machine does not help, because the config naming them is
dropped. Running them beside klein and offering their tools as dynamic tools is
the fix, and it is not implemented yet.

> **On the server's side**, `--listen` is the only way to open a socket: gallium
> reads no environment variable and no config key for it, so an address is always
> visible in the command that started the server. (It used to honour
> `[agent] listen`, which meant a config file could quietly turn a *spawned*
> server into a listener that never spoke stdio; that key is now read only to
> warn about it.)

#### Reaching a server on another machine

`appserver.address` dials an app-server that is already listening instead of
spawning one, so the agent can run where the GPU is while klein stays on your
laptop. The protocol is identical over the wire — including the direction that
runs backwards, where the server calls back for klein's tools, which then run
**locally**, against your files.

On the server (rs-gallium takes its listen address as `--listen`, and nowhere
else — no environment variable, no config key):

```bash
gallium app-server --listen 127.0.0.1:47821 --config configs/qwen3.8.toml
```

On the client:

```toml
[llm]
backend = "appserver"

[appserver]
address         = "127.0.0.1:47821"   # e.g. the local end of an SSH tunnel
approval_policy = "on-request"
```

> **This connection is unauthenticated and unencrypted.** Anything that can reach
> that port runs turns on that agent — the model, the machine's time, and
> whatever tools that server lends. For rs-gallium over a socket that is not a
> shell, since it lends none; for a server that does serve its own tools it is
> everything they can do, as the user it runs as. Bind it to loopback and reach
> it through an SSH tunnel (`ssh -N -L 47821:127.0.0.1:47821 gpubox`), or use a
> Tailscale/WireGuard address where the overlay does the authenticating. klein
> gives `address` no default for this reason.

`command`, `args`, `env` and `config` configure a server klein **starts**, so
setting any of them alongside `address` is rejected rather than ignored: that
process was configured wherever it runs, and silently dropping a `MODEL_PATH`
would leave you believing you had chosen a model.

Two behaviours are worth knowing:

- **Being displaced is normal.** A server like gallium serves one client at a
  time and prefers the newest, closing the older connection — which is what keeps
  a laptop that slept from locking you out of your own box. klein reports that as
  the session being taken over, not as the backend dying.
- **Reconnects happen on your next turn.** klein redials when you ask for
  something, never in the background (two idle klein instances would otherwise
  take the session from each other forever). Thread ids do not survive the
  reconnect — they belong to the connection — so that turn starts a fresh thread
  on the server. Your conversation history is klein's and is unaffected; what is
  lost is the server-side context of the old thread.

#### Reaching an MCP server from a remote app-server

By default klein hands the app-server its MCP server definitions as config and
the server launches them **itself**. Over `address` that means launching on *that*
machine: the binary has to exist there, it runs as whoever started the server, and
anything it reports about the filesystem is about the wrong host. A `tree_dir`
that walks the GPU box while you read it as an answer about your laptop is the
failure mode, and nothing errors.

`proxy_mcp_servers` inverts it. Name a server — the bare `[mcp.<name>]` key — and
klein connects to it locally and offers its tools to the app-server as dynamic
tools, the same way `workspace_tools` offers `Read`/`Bash`:

```toml
[appserver]
address           = "127.0.0.1:47821"
proxy_mcp_servers = ["godevmcp"]      # or ["*"] for every connected server

[mcp.godevmcp]
type    = "stdio"
command = "godevmcp"
args    = ["serve"]
```

A proxied server is left out of the config klein sends, so it is not also started
on the far side under the same tool names. An unrecognized name is logged with the
list of connected servers and the session continues.

Dialing with a stdio MCP server you have *not* proxied logs a warning naming the
setting, because that is the case that starts cleanly and then answers about the
wrong machine. It stays a warning: a remote host that genuinely has the server
installed is a real setup, and klein cannot tell the two apart.

**The cost, and `defer_mcp_tools`.** Every advertised tool's schema travels in
`thread/start` and stays for the life of the thread — klein's own 20 tools are
already ~13 KB (~3.2k tokens), and a 24-tool MCP server roughly doubles it. That
is why `proxy_mcp_servers` is opt-in per server rather than on by default.

`defer_mcp_tools = true` asks the server to *register* the proxied tools without
*advertising* them, so they cost nothing until the server's own discovery tool
surfaces one. klein's own tools stay advertised either way — they are used on
nearly every turn.

> **Requires server support.** The flag rides as `"advertised": false` on each
> deferred entry in `dynamicTools`. A server that has never heard of the key
> ignores it and advertises everything, so setting this is harmless there — it
> simply saves nothing. A server that honours it but offers **no** way to discover
> what was held back makes every proxied tool invisible. klein cannot detect
> either case (nothing acknowledges the flag), which is why this defaults to off
> and stays a deliberate choice.

### `agent` — Agent behaviour

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `max_iterations` | int | `30` | Max ReAct loop iterations before giving up |
| `log_level` | string | `"info"` | Log level: `debug`, `info`, `warn`, `error` |
| `max_tool_result_runes` | int | `16000` | Inline budget for one tool result; longer results are offloaded to a file |
| `auto_approve` | bool | `false` | Start sessions with [auto-approve](#auto-approve) on. Ignored, with a warning, in a project's `.agents/settings.toml` |

**`max_tool_result_runes`** keeps a single tool result from consuming the whole
context window. A result over the budget is written to
`~/.klein/projects/<project>/tool_results/<tool-use-id>.txt` and replaced in the
conversation by a stub naming that path plus a short preview; the directory is on
the filesystem allowlist, so the agent can `Read` it back (and page it with
`offset`/`limit`). The budget counts **runes, not bytes**, so CJK text gets the
same effective room as ASCII. Interactive mode only — one-shot runs keep every
result inline and in memory. `0` selects the default.

### `bash` — Bash tool settings

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `whitelisted_commands` | array | *(see below)* | Commands that run without approval prompt |

Default whitelisted commands:
```
go build, go test, go run, go mod tidy, go fmt, go vet
git status, git log, git diff
ls, pwd, cat, head, tail, grep, find, echo, which
make
npm install, npm run, npm test
```

### `tools` — tool families

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `task_tracking` | string | `"deferred"` | How the task tools (`TaskCreate`, `TaskUpdate`) are offered: `deferred` — in the ToolSearch catalog, loaded only if the model asks for them; `preload` — offered from the first request; `off` — not registered |

Task tracking is opt-in. A session that never loads the task tools pays
nothing for them. Once it does, klein shows the current list to the model in
the situation message on every step, so there is no tool for reading it back.
The list belongs to the session: it is kept beside the session file, a fresh
session starts empty, `--continue` resumes it, and `/clear` empties it. A
subagent keeps its own list, and gets the task tools only when its definition
names them or the mode is `preload`. Design: `doc/task_management_design.md`.

### `profiles` and `subagent` — subagents on a second LLM

A session can direct subagents that run on a different model, for example codex
directing a local one. File reads and tool output stay in the subagent's
context; the session gets a short report. Design:
`doc/director_worker_design.md`.

```toml
[llm]                              # the director
backend = "codex"

[profiles.local]                   # same fields as [llm]
backend        = "openai"
model          = "local-model"
base_url       = "http://gpu-box.local:8080/v1"
api_key_env    = "LOCAL_LLM_API_KEY"
context_window = 32768

[subagent]
profile = "local"

[appserver]                        # applies to codex as well
proxy_mcp_servers = ["*"]          # one MCP connection for both models
defer_mcp_tools   = true
```

Setting `profile` is all it takes: with any role, klein then tells the session's
model how to delegate to its workers and review them. A role whose `tools` list
leaves out `Task` (such as `game`) is unaffected.

`[subagent]` fields:

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `profile` | string | — | The `[profiles.<name>]` entry subagents run on. Must be a direct backend (`openai`, `anthropic`, `gemini`). Unset: subagents use the session's LLM |
| `mcp_tools` | string[] | — | MCP tools a worker may call although they do not declare themselves read-only, as `"server:tool"` or `"server:*"` |
| `max_parallel` | int | `1` | Concurrent workers, at most 3 |
| `report_max_chars` | int | `4000` | Report length. A longer one is saved to a file the report names |

With a profile set, subagents are **read-only by default**: no `Write`, `Edit` or
`Bash`, and only MCP tools that declare `readOnlyHint` or are listed in
`mcp_tools`. An agent file whose `tools:` list lacks `ToolSearch` gets no MCP
tools beyond those it names. The session can permit more for one `Task` call:

- `write_paths` lists the files that call may change: a file, or `dir/**`. Deny
  rules in `permissions.json` still win, and `dir/**` never covers `.git`,
  `.klein`, `.claude`, `.agents` or `.codex`.
- `mcp_tools` lists extra MCP tools, in the same form as the setting.
- `bash` lets the call run shell commands in a sandbox (Seatbelt on macOS,
  `bwrap` on Linux, which must be installed). They have no network, cannot change
  the working directory, and cannot read the rest of your home directory. They can
  read every file in the working directory, `.env` included.
- `resume` continues an earlier run by its id. Permissions do not carry over.

klein records what a permitted call changes. The session reads it with `TaskDiff`
and closes it with `TaskResolve` (accept or revert); until then no other task may
write. Changes left open at the end of a turn are listed to you. The record is in
memory only: after you quit klein, revert is no longer possible.

You are asked before a grant takes effect when the session itself would have to
ask: with codex, if `codex.sandbox_mode` is `read-only`; otherwise, unless a
permission rule already allows it. With nobody to ask, a `read-only` codex
session is refused.

The worker's tools run in klein's process, so the model server needs no access to
your files. What the worker reads is sent to that server as prompt text.

`klein claw` and `--serve` do not offer workers to a codex or app-server session.

### `mcp` — MCP server integration

`mcp` is a **map of server name → config**, matching the Claude Code / Cursor
shape — one table per server, keyed by name:

```toml
[mcp.browser-sandbox]
command = "docker"
args    = ["run", "-i", "--rm", "chromedp-container-mcp:latest"]

[mcp.docs]
url = "https://example.com/mcp"

# env is a sub-table of the server it belongs to
[mcp.browser-sandbox.env]
API_KEY = "…"
```

A Claude Code `mcpServers` entry translates key-for-key: the JSON object
`"docs": { "url": … }` becomes the table `[mcp.docs]`.

**Per-server fields:**

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `command` | string | stdio | Executable to launch (its presence infers `type: stdio`) |
| `args` | array | — | Command-line arguments |
| `env` | object | — | Environment variables `{ "KEY": "VAL" }` |
| `url` | string | sse | HTTP/SSE endpoint URL (its presence infers `type: sse`) |
| `type` | string | — | `stdio`, `sse`, or `http`. Inferred from `command`/`url` when omitted — note a bare `url` infers **`sse`**, so a streamable-HTTP server needs `"type": "http"` written out |
| `enabled` | bool | — | Defaults to **true**; set `false` to keep but disable |
| `allowed_tools` | array | — | Whitelist of tool names from this server |
| `approval` | string | — | Which of this server's tools ask before running: `auto` (default) asks for a tool the server annotates `destructiveHint: true` (and not `readOnlyHint: true`); `always` asks for every tool; `never` asks for none. Annotations are the server's own claim, so under `auto` they only add prompts — an unannotated tool runs without one, as before |
| `authorization_token` | string | — | Sent as `Authorization: Bearer <token>` (http/sse only) |
| `headers` | object | — | Extra HTTP headers `{ "KEY": "VAL" }`, added verbatim (http/sse only) |
| `oauth` | table | — | Sub-table turning on the OAuth flow instead of a static token — see [OAuth servers](#oauth-servers) (http/sse only) |

The server name is the map key (also the tool-name prefix). Add/list/remove
servers by hand or with the **`klein mcp`** subcommand (Claude-Code-style):

```bash
klein mcp add browser-sandbox -- docker run -i --rm --init --shm-size 1g chromedp-container-mcp:latest
klein mcp add docs --url https://example.com/mcp
klein mcp add x -e API_KEY=secret -- my-mcp-server
klein mcp list
klein mcp remove browser-sandbox
klein mcp login datadog                 # OAuth servers only — see below
klein mcp logout datadog
klein mcp --settings ./team-settings.toml add docs --url https://example.com/mcp
```

`add` edits `~/.klein/settings.toml` — or the file named by `--settings` — by
splicing just that server's table, so comments, key order and spacing everywhere
else in the file survive it. Everything after `--` is the stdio command and its
args; `--url` makes an sse server; `-e KEY=VAL` adds env vars.

#### OAuth servers

A server that speaks OAuth 2.1 instead of taking a pasted token gets an
`[mcp.<name>.oauth]` sub-table. Writing the table is the opt-in — `enabled`
defaults to true, and is only worth writing out to keep a configured block while
turning it off:

```toml
[mcp.datadog]
type = "http"
url  = "https://mcp.datadoghq.com/api/unstable/mcp-server/mcp"

[mcp.datadog.oauth]
scopes        = ["mcp_all"]
redirect_port = 33418
```

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `enabled` | bool | `true` | Writing the table turns the flow on; set `false` to keep the block but disable it |
| `scopes` | string[] | — | Scopes requested at authorization. Empty sends no `scope` parameter and lets the server apply its default |
| `redirect_port` | int | `33418` | Loopback port the login callback listens on. Keep it stable: a dynamically registered client is bound to the exact `redirect_uri` it registered with |
| `client_id` | string | — | A client registered ahead of time. Empty asks for dynamic client registration (RFC 7591) at login, which is what a public CLI client normally wants |
| `client_secret` | string | — | For the rare confidential client. A server advertising `token_endpoint_auth_methods_supported: ["none"]` wants this empty |

OAuth replaces `authorization_token` rather than merging with it — the flow owns
the `Authorization` header — but `headers` entries are still sent, so a server
behind an API gateway can have both. `oauth` on a **stdio** server is rejected at
load rather than silently ignored: an inert credential setting looks configured.

**Logging in is a deliberate, one-time step.** A session that finds no stored
credentials says so and stops; it never opens a browser on its own. Anything else
would have a scheduled `klein claw` run launch a browser on a machine nobody is
watching and block the turn until it timed out.

```bash
klein mcp login datadog                 # opens a browser, waits on the loopback callback
klein mcp login datadog --no-browser    # prints the URL instead of launching one
klein mcp login datadog --paste         # skip the listener; type the code back by hand
klein mcp logout datadog                # forget the token *and* the client registration
```

The same flow is reachable from inside a session as `/mcp login <server>` (and
`/mcp list`), so a session that hit the "needs an interactive login" warning does
not have to be abandoned to fix it. What neither can do is retrofit the tools onto
the **running** session — MCP servers are connected once at startup, so a freshly
authorized server is reachable from the next run.

Use `--paste` when the loopback listener cannot work: a server that finishes on a
page showing a one-time code rather than redirecting, or a browser running on a
different machine than klein (the redirect would land on *that* machine's
loopback). It accepts the bare code, the whole URL you landed on, or just the
query string.

Credentials live in `<base_dir>/mcp-auth/<server>.json`, one file per server,
mode `0600`, holding the token and the client registration together — dynamic
registration mints a *new* client each time it runs, so the registration is
persisted rather than redone. Because the path derives from `base_dir`, an
interactive session, `klein claw` and `klein mcp login` all share one login; a
second instance started with its own `--settings` gets its own. After the first
login, refresh happens on its own and needs no browser.

**CAD servers for the `cad` role.** The `cad` role does not hard-code any MCP
tool names — it discovers whatever is connected via `ToolSearch`, so it works
before you configure anything and picks servers up once you do. Autodesk's
[Fusion MCP server](https://blog.autodesk.io/fusion-mcp-server/) is streamable
HTTP on port 27182:

```toml
[mcp.fusion]
type = "http"
url  = "http://127.0.0.1:27182/mcp"
```

Two things to know about it: `"type": "http"` must be explicit (a bare `url`
infers `sse`), and the server only answers **while Fusion is running** — it
binds loopback, so reaching an instance on another machine needs an SSH tunnel
or port-forward to that host.

**Call of Dragons for the `game` role.** The `game` role drives the game on an
Android device through [nautilus-mcp](https://github.com/fpt/nautilus-mcp) —
almost entirely through its `nautilus_run` tool, which runs whole checked
commands (`cod.marches`, `cod.gather X Y`, `cod.rally`, …). Register the
server under the name `nautilus`; for a whole-agent backend, proxy it too:

```toml
[mcp.nautilus]
command = "nautilus-mcp"

[appserver]                        # or [codex]: only for those backends
proxy_mcp_servers = ["nautilus"]
```

Leave `defer_mcp_tools` off for it: the role relies on `nautilus_run`'s
description, which lists the commands, being visible from the first turn.

The role's `tools:` is a **hard cap** — the nautilus tools it names, plus
`TodoWrite` and `AskUserQuestion`; no shell, no file edits. That cap is
enforced on klein's own backends (`anthropic`, `openai`, `gemini`). A
whole-agent backend (`appserver`, `codex`) is offered its tools when it
starts, before any role is chosen, and a spawned app-server brings its own
built-in tools besides; there the role's prompt applies but its cap does not.

### Example settings file

```toml
[llm]
backend    = "anthropic"
model      = "claude-sonnet-5-5"
thinking   = true
max_tokens = 4096

[agent]
max_iterations = 20

[bash]
whitelisted_commands = ["go build", "go test", "git status", "make"]

[mcp.godevmcp]
command       = "godevmcp"
allowed_tools = ["outline_go_package", "read_godoc"]
```

---

## 3. Permission Rules

Permission rules control which tool calls are automatically allowed or blocked, without prompting.

### Interactive approval dialog

When a destructive tool call (`Write`, `Edit`, `MultiEdit`, `Bash`, or an MCP
tool its server's [`approval`](#mcp--mcp-server-integration) setting marks) requires approval, klein shows:

```
> Proceed with this action?
  Yes
  Always (save to project)
  No
```

| Choice | Effect |
|--------|--------|
| **Yes** | Allow this one call |
| **Always (save to project)** | Append an allow rule to `.klein/permissions.json` (persists across sessions); also takes effect immediately for the rest of the current session |
| **No** | Cancel the tool call |

The pattern saved by "Always (save to project)" is inferred from the argument:
- File tools: first path segment + `/**` (e.g. `src/foo/bar.go` → `src/**`)
- Bash: first two words + ` *` (e.g. `go build ./...` → `go build *`)

### Auto-approve

With auto-approve on, klein answers routine requests itself. It is off unless you
turn it on:

- `klein --auto-approve` for one session
- `/auto-approve on`, `off` or `status` in the REPL, from the next request on
- `auto_approve = true` under `[agent]` in `~/.klein/settings.toml`, for every
  session (`--auto-approve=false` turns it off for one)

While it is on, the input prompt reads `[auto-approve] >`.

| Request | With auto-approve on |
|---------|----------------------|
| klein's own `Bash`, `Write`, `Edit`, `MultiEdit` | Run. **klein's `Bash` is not sandboxed**, so this covers any command the model chooses |
| MCP tools | Run, if the server is in your klein settings without `approval = "always"` |
| What a director permits a worker | Granted, under the same MCP rule. A `read-only` codex still asks before a worker may write |
| Codex's own commands and edits | Codex's sandbox is opened (below). Anything outside it still asks |
| Anything a deny rule covers, or might | As with the mode off. With a deny rule for `Bash`, a line that chains commands asks |
| Questions, plan approval, MCP forms | Always yours to answer |

**Codex.** Codex asks mostly because its sandbox blocks the network and writing to
`.git`, which `git`, `gh` and package managers need. So the mode adds both to a
`workspace-write` sandbox, and takes them away again with the first turn after you
turn it off. Other files stay protected. The cost: any command in the sandbox can
then send what it can read over the network, and change the repository's git
configuration and hooks, which run outside the sandbox when you next use git.
`sandbox_workspace_write.network_access = false` keeps the network closed.

### File locations (merged in priority order, lowest first)

| File | Scope | Notes |
|------|-------|-------|
| `~/.klein/permissions.json` | User-wide | Applied to all projects |
| `{workingDir}/.klein/permissions.json` | Project | Committable; shared with team |
| `{workingDir}/.klein/permissions.local.json` | Project-local | Add to `.gitignore` |

Rules from higher-priority files override lower-priority ones when patterns conflict.

### File format

```json
{
  "rules": [
    { "tool": "Write",  "pattern": "src/**",     "behavior": "allow" },
    { "tool": "Bash",   "pattern": "go build *", "behavior": "allow" },
    { "tool": "Bash",   "pattern": "rm *",       "behavior": "deny"  }
  ]
}
```

### Rule fields

| Field | Type | Description |
|-------|------|-------------|
| `tool` | string | Tool name in PascalCase (e.g. `Write`, `Bash`, `Edit`), an MCP tool's name, or `*` for every tool |
| `pattern` | string | Pattern matched against the tool's primary argument (see below) |
| `behavior` | string | `"allow"` or `"deny"` |

### Pattern syntax

| Pattern | Matches |
|---------|---------|
| `""` (empty) | Every call to this tool (blanket allow/deny) |
| `"src/**"` | Path is `src` or starts with `src/` |
| `"*.go"` | Any `.go` file at root level (`filepath.Match` semantics) |
| `"go build *"` | Bash command starting with `go build ` (trailing `*` wildcard) |
| `"go test *"` | Bash command starting with `go test ` |

For `Write`/`Edit`/`MultiEdit`, the pattern is matched against the file path.
For `Bash`, the pattern is matched against the full command string.

### Hardcoded deny rules (cannot be overridden)

These are blocked unconditionally regardless of any allow rules:

| Pattern | Reason |
|---------|--------|
| `rm -rf /` | Filesystem wipe |
| `rm -rf /*` | Filesystem wipe |
| `:(){:\|:&};:` | Fork bomb |

### Injection detection (§6.4)

These shell constructs are always rejected before any rule check:

| Construct | Example |
|-----------|---------|
| `$()` command substitution | `git log --format=$(cat /etc/passwd)` |
| Backtick substitution | `` echo `whoami` `` |
| `${}` parameter expansion | `echo ${HOME}` |
| `<()` process substitution | `diff <(ls /a) <(ls /b)` |
| Heredoc (`N<<`) | `bash 0<<EOF` |

Error format: `SECURITY: Command blocked — contains <reason>.`

---

## 4. Roles and Skills

Klein has two kinds of prompt, in the same format but with different jobs.

**A role is a startup prompt.** It is chosen once, when a session opens, and
never switched — it gives the session its identity. Roles are selected with
`-r`/`--role`, or fixed by an entry point (`klein claw` always opens `claw`;
`klein review` always opens `review`).

**A skill is a task capability**, reached from *inside* a session: the model
loads one with `ReadSkill` as it works, the gateway runs one for a single
message with `/<skill>`, and `schedules[].skill` picks one for a scheduled turn.

| | Role | Skill |
|---|---|---|
| File | `roles/{name}/ROLE.md` | `skills/{name}/SKILL.md` |
| Built-in | `code`, `cad`, `claw`, `game`, `review` | `github`, `web`, `report`, `research-stock`, `market-narratives`, `create-skill` |
| Chosen | Once, at startup | Any time, per turn |
| Selected by | `-r`, `klein claw`, `klein review` | `ReadSkill`, `/<skill>`, `schedules[].skill` |
| Listed in `/list` | No | Yes |

Passing a skill to `-r` is an error, since a skill was never written to open a
session:

```
$ klein -r report
Error: "report" is a skill, not a role — roles start a session, skills are used
within one (roles: cad, claw, code, game, review)
```

Both kinds are searched in the same priority order (last wins), with `roles` or
`skills` as the directory name:

1. Built-in, embedded in the binary (`internal/skill/roles/*/ROLE.md`, `internal/skill/skills/*/SKILL.md`)
2. `~/.claude/{roles,skills}/` → `~/.agents/…` → `~/.klein/…` (personal)
3. `.claude/{roles,skills}/` → `.agents/…` (project — highest)

So a project `.claude/roles/code/ROLE.md` replaces the built-in `code` role.

`--skills <dir>` appends to this ladder above rung 3, so a definition from an
explicitly named directory beats every convention-based one. It is repeatable,
and later flags win over earlier ones. It carries **skills only**: a role gives a
session its identity, which a directory named in passing on the command line
should not be able to supply.

### Frontmatter fields

Roles and skills share this format; a `ROLE.md` simply lives under `roles/`.

### Frontmatter fields

```yaml
---
name: my-skill
description: What this skill does
allowed-tools: Read, Write, Bash, WebFetch
argument-hint: "Describe what you want"
user-invocable: true
model: claude-sonnet-5-5
disable-model-invocation: false
---
```

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `name` | string | directory name | Identifier: the name a role is selected by (`-r`), or a skill is invoked by |
| `description` | string | `""` | Shown in `/help` and skill listings |
| `allowed-tools` | string | `""` | Tools loaded **up front**. Every skill also gets **`ToolSearch`**: any tool not listed (incl. MCP tools, which can't be enumerated) stays deferred and the model loads it on demand. Omit `allowed-tools` to start from a small default core (Read/LS/Glob/Grep/Write/Edit/Bash) and search for the rest. (The CLI `--allowed-tools` flag is a hard restriction — no ToolSearch.) |
| `argument-hint` | string | `""` | Usage hint displayed to the user |
| `user-invocable` | bool | `true` | Skills only: set `false` to hide from `/list`. Roles are never listed there |
| `model` | string | `""` | Override model for this role/skill; empty = use settings default |
| `disable-model-invocation` | bool | `false` | Skip LLM call entirely (internal/testing use) |

### Template variables in role/skill content

| Variable | Replaced with |
|----------|--------------|
| `$ARGUMENTS` | Full user input string |
| `$0` … `$9` | Positional arguments parsed from input |
| `{{workingDir}}` | Absolute path of `--workdir` |

---

## 5. Gateway Configuration (`klein claw`)

The gateway is the `klein claw` subcommand, not a binary of its own. Its
configuration is the **`[claw]` section of `settings.toml`**;
run it with `klein claw` (add `--settings <path>` to select a different file).

By default `klein claw` starts an **embedded, in-process agent server** on an
ephemeral loopback port — no separate `klein --serve` needed. Set `agent_addr`
(or pass `--agent-addr`) to dial a remote agent instead.

### Shared paths — `base_dir`

Sessions, memory, and the schedule store are **not** configured in the `claw`
block. They derive from the top-level **`base_dir`** (default `~/.klein`, shared
with the CLI), so the agent's `Schedule*` tools and the scheduler always agree on
files, and the `[SESSION LOG]` path the gateway injects matches where the agent
persists:

| Path | Derived from |
|------|--------------|
| Sessions | `<base_dir>/sessions/` |
| Memory (`MEMORY.md`, `daily/`, `runs/`) | `<base_dir>/memory/` |
| Schedule store | `<base_dir>/schedules.json` |
| MCP OAuth credentials | `<base_dir>/mcp-auth/<server>.json` |

**Multiple instances:** give each a settings file with its own `base_dir` and
Discord token — everything else isolates automatically (the embedded server's
ephemeral port avoids collisions):

```bash
klein claw                                    # default instance (~/.klein)
klein claw --settings ~/work/settings.toml    # isolated instance (its own base_dir)
```

### Interactive CLI — `klein claw repl`

`klein claw repl` opens an interactive terminal chat that shares claw's tools
(memory, schedules, MCP) and backend (LLM + `base_dir`) but keeps its **own
session** (message history separate from Discord peers and scheduled runs). It's
the local frontend for inspecting and curating memory and schedules — e.g. "list
my schedules", "add a weekday 8am market briefing", "what do you remember about
me". It does **not** start Discord or the scheduler; because state is file-backed
under `base_dir`, a schedule it creates lands in `<base_dir>/schedules.json`,
which a running `klein claw` gateway live-reloads.

```bash
klein claw repl                                  # default instance
klein claw repl --settings ~/work/settings.toml  # a specific instance's tools/data
klein claw repl --role code                       # override the session role (default: claw)
```

### `claw` block fields

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `agent_addr` | string | `""` (embedded) | Empty = start an embedded in-process agent server; set to dial a remote `klein --serve` |
| `working_dir` | string | — | Working directory passed to the agent |
| `session_timeout` | string | `"30m"` | Inactivity timeout (Go duration, e.g. `"1h"`) |

> The LLM **model** and **max_iterations** are owned by the agent via the same
> `settings.toml` (`llm.model`, `agent.max_iterations`) — the `claw` block does
> not set them.

### `discord` block

| Field | Type | Description |
|-------|------|-------------|
| `token` | string | Discord bot token |
| `allowed_guild_ids` | array | Guild IDs to respond in; empty = all |
| `allowed_channel_ids` | array | Channel IDs to respond in; empty = all |
| `allowed_user_ids` | array | User IDs allowed to interact; empty = all |
| `mention_only` | bool | Only respond when @mentioned in guild channels |

### `memory` block

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `max_notes` | int | `30` | Maximum recent daily notes to retain |

> The memory directory is **not** set here — it is `<base_dir>/memory/`.
> Only `max_notes` is read from this block.

### `schedules` block (and the dynamic store)

`schedules` is an array of recurring jobs. Timing is a standard 5-field
**cron expression** evaluated in a required **timezone** (the legacy
`at`/`interval` fields are retired — `"08:00 daily"` = `"0 8 * * *"`,
`"every 6h"` = `"0 */6 * * *"`). Agent-created schedules (via `ScheduleCreate`)
are stored in `<base_dir>/schedules.json` and merged with these at runtime; the
scheduler live-reloads that file, so no restart is needed.

| Field | Type | Description |
|-------|------|-------------|
| `name` | string | Unique id (used for logs + reconciliation; reused name = update) |
| `enabled` | bool | Whether the job runs |
| `cron` | string | **Required.** Standard 5-field cron in `timezone`, e.g. `"0 8 * * 1-5"` = weekdays 08:00, `"0 */6 * * *"` = every 6h |
| `timezone` | string | **Required.** IANA tz the cron is evaluated in (e.g. `"Asia/Tokyo"`) — required so schedules never silently depend on server-local time |
| `prompt` | string | The task **executed** at fire time by a headless agent. Write it as the work itself (`今朝の主要イベントをまとめて`), never as a scheduling request (`毎朝8時に…送って` — `ScheduleCreate` rejects such prompts). |
| `skill` | string | Skill for the run. Use `"report"` (headless deliverable generator) for briefings; conversational skills tend to ask questions no one will answer. |
| `silent` | bool | Run but never post the response (data-collection jobs) |
| `channel_type` / `channel_id` | string | Output channel (required unless silent) |
| `run_at_start` | bool | Fire once immediately when (re)started |

At fire time the gateway prepends a `[SCHEDULED RUN]` block (schedule name +
channel) telling the agent it is an automated run with no user present, so it
executes the task instead of conversing.

Every scheduled run's output (including silent runs) is also appended to a
daily **run log** at `<base_dir>/memory/runs/YYYY-MM-DD.md`, timestamped with
the schedule name. Later jobs can read it via `MemoryGet path=runs/<date>.md`
or `MemorySearch` — e.g. a nightly memory job that distills the day's cron
outputs (market reports, etc.) into daily notes and MEMORY.md:

```toml
[[claw.schedules]]
name     = "nightly-memory"
enabled  = true
cron     = "0 22 * * *"
timezone = "Asia/Tokyo"
skill    = "claw"
silent   = true
prompt   = "今日の runs/ ログ（MemoryGet path=runs/今日の日付.md）とMEMORY.md・daily ノートをレビューし、残す価値のある発見（ウォッチ銘柄に関わる市場の動きなど）を今日の daily ノートに要約して保存して。レポートの丸写しはしないこと。"
```

> **The dynamic store is still JSON.** `<base_dir>/schedules.json` — what
> `ScheduleCreate` writes and the scheduler live-reloads — keeps the same field
> names in JSON. It is a queue the agent maintains, not a file anyone hand-edits,
> so it gained nothing from the move to TOML.

> The legacy single-job `heartbeat` block is **retired**. A leftover
> `[claw.heartbeat]` table is ignored (unknown keys don't error) — move the job
> into `schedules` with a cron expression instead (`interval = "24h"` anchored to
> gateway start becomes e.g. `cron = "45 23 * * *"` at a real wall-clock time).

### Example `settings.toml` with a `claw` section

```toml
base_dir = "~/.klein"

[llm]
backend = "anthropic"
model   = "claude-sonnet-5-5"

[agent]
max_iterations = 30

[claw]
session_timeout = "30m"

[claw.discord]
token               = "BOT_TOKEN_HERE"
allowed_guild_ids   = ["123456789"]
allowed_channel_ids = ["987654321"]
mention_only        = true

[claw.memory]
max_notes = 30

# One [[claw.schedules]] block per job — the double brackets make it an array,
# so repeat the whole block to add a second schedule.
[[claw.schedules]]
name         = "nightly-memory"
enabled      = true
cron         = "45 23 * * *"
timezone     = "Asia/Tokyo"
skill        = "claw"
silent       = true
channel_type = "discord"
channel_id   = "987654321"
prompt       = "今日の runs/ ログと MEMORY.md・daily ノートをレビューし、残す価値のある発見を今日の daily ノートに要約して保存して。"
```

Run it with `klein claw` (embedded agent) — no separate server process needed.

---

## 6. Environment Variables

| Variable | Required | Description |
|----------|----------|-------------|
| `ANTHROPIC_API_KEY` | If `backend=anthropic` | Anthropic API key |
| `OPENAI_API_KEY` | If `backend=openai` | OpenAI API key |
| `GEMINI_API_KEY` | If `backend=gemini` | Google Gemini API key |

> The Discord bot token is **not** read from the environment — set
> `claw.discord.token` in `settings.toml` (see [§5](#5-gateway-configuration-klein-claw)).

---

## 7. User Data Directories

All persistent data lives under `$HOME/.klein/` (interactive mode only; one-shot mode is memory-only).

```
$HOME/.klein/
├── settings.toml                        # Default settings (see §2)
├── permissions.json                     # User-wide permission rules (see §3)
├── projects/
│   └── {project-basename}-{hash}/      # One directory per project
│       ├── project_info.txt            # Project path and metadata
│       ├── sessions/                   # One file per interactive run
│       │   ├── YYYYMMDDTHHMMSS.ffffff.json
│       │   └── YYYYMMDDTHHMMSS.ffffff.json.tasks.json  # that session's task list
│       └── history.txt                 # Readline command history
├── sessions/                            # Per-session Connect-gRPC state (serve mode / gateway)
├── mcp-auth/                            # OAuth credentials, one file per MCP server (mode 0600)
│   └── {server}.json                   # Token + client registration; `klein mcp login` writes it
└── memory/
    ├── MEMORY.md                        # Long-term memory
    ├── daily/
    │   └── YYYY-MM-DD.md               # Daily journal notes
    └── runs/
        └── YYYY-MM-DD.md               # Scheduled-run log
```

> The gateway's own paths derive from the top-level `base_dir` (default
> `~/.klein`), not a `claw/` subdirectory — see [§5](#5-gateway-configuration-klein-claw).

**Project directory naming:** `{basename}-{8-char hash of absolute path}`
Example: `/Users/you/dev/my-app` → `my-app-a1b2c3d4/`

### Interactive sessions

Each interactive run gets **its own file** under the project's `sessions/`
directory, so a plain `klein` starts fresh without overwriting what came before.
`klein --continue` resumes the most recently *used* session — ordering is by
modification time, so a session started days ago but worked in today is the one
you get.

A session file is written only once a run has an actual exchange: starting
`klein` and quitting leaves nothing behind, and so cannot shadow the real
conversation before it. A pre-existing `session.json` from before per-run
sessions is migrated into `sessions/` on first use, keeping it resumable.

### Per-project permission files

```
{workingDir}/
└── .klein/
    ├── permissions.json          # Committable project rules
    └── permissions.local.json    # Local-only rules (add to .gitignore)
```

---

## Quick Reference

| Need | Where |
|------|-------|
| Change LLM model | `--model` flag or `llm.model` in settings TOML |
| Pre-approve a file path | `.klein/permissions.json` → `allow` rule for `Write`/`Edit` |
| Block a command | `.klein/permissions.json` → `deny` rule for `Bash` |
| Limit tools for a skill | `allowed-tools` in `SKILL.md` frontmatter |
| Add a safe bash command | `bash.whitelisted_commands` in settings TOML |
| Increase iteration limit | `agent.max_iterations` in settings TOML |
| Use an OpenAI-compatible endpoint | `llm.base_url` (+ `llm.api_key_env`) in settings TOML |
| Authorize an OAuth MCP server | `[mcp.<name>.oauth]` in settings TOML, then `klein mcp login <name>` |
