# AGENTS.md

This file provides guidance to AI agent when working with code in this repository.

## Development Commands

**Build and Run:**
```bash
# Interactive mode (default)
go run klein/main.go                         # Start interactive REPL
go run klein/main.go -b anthropic            # Interactive with Anthropic
go run klein/main.go -r explore              # Open the session with the explore agent

# One-shot mode
go run klein/main.go "your requirements"     # Run with requirements

# Connect server mode (standalone; the gateway can also embed this in-process)
go run klein/main.go --serve -b anthropic    # Start Connect-gRPC server on :50051

# Gateway (klein claw subcommand — reads the [claw] section of settings.toml)
go run klein/main.go claw                     # Start the gateway (embedded agent server)
go run klein/main.go claw --settings other.toml   # Isolated instance (own base_dir + Discord)
go run klein/main.go claw repl                # Interactive CLI sharing claw's tools/backend (own session)

# AI code review (harness-driven; klein never runs git/gh)
go run klein/main.go review --input req.json --output result.json --workdir /path/to/pr-head

# Build commands
go build -o output/klein ./klein             # Build agent binary (includes `klein claw`)
make build-all                               # Build all binaries
go build ./...                               # Build all packages
go mod tidy                                  # Download/update dependencies

# Protobuf code generation (requires buf, protoc-gen-go, protoc-gen-connect-go)
make proto                                   # Regenerate Connect-gRPC stubs
```

**Interactive Mode Usage:**
```bash
# Start interactive mode
go run klein/main.go

# Then use slash commands or natural language:
> Create a HTTP server with health check endpoint
> Analyze the current codebase structure  
> Write unit tests for the ReactAgent
> List files in the current directory
> Run go build and fix any errors
> /help    # Show available commands
> /clear   # Clear conversation history
> /quit    # Exit interactive mode
```

**Interactive Mode Features:**
- **Readline Support**: Full cursor movement, arrow keys, and command history
- **Autocomplete**: Tab completion for slash commands and file paths
- **Unified Command Handler**: All commands start with `/` to avoid conflicts
- **Session Persistence**: Conversation history preserved between sessions

**One-shot Mode Usage:**
```bash
go run klein/main.go "Create a HTTP server with health check endpoint"
go run klein/main.go "List files in current directory" 
go run klein/main.go "Run go build on this project"

# Multi-backend support
go run klein/main.go -b anthropic "Analyze this codebase"
go run klein/main.go -b openai -m gpt-6-luna "Create a REST API"
go run klein/main.go -b gemini -m gemini-4-carbon "Optimize this code"
go run klein/main.go -b anthropic "Write unit tests"

# Custom skills can be placed in .claude/skills/ (project) or ~/.claude/skills/ (personal)
# Built-in skills are embedded in the binary; custom skills override by name
```

**Advanced Usage Examples:**
```bash
# Code analysis with ReAct reasoning
go run klein/main.go "Analyze the ReAct pattern implementation and suggest improvements"

# Code generation with tool usage
go run klein/main.go "Create a REST API with user authentication using Go"

# Testing and validation
go run klein/main.go "Write comprehensive unit tests for the ReactAgent"

# Refactoring with dependency injection
go run klein/main.go "Refactor this code to use proper dependency injection"

# Multi-step development workflow
go run klein/main.go "Create a new microservice with Docker support, tests, and documentation"
```

**Testing:**
```bash
go test ./...                      # Run all tests
go test -v ./...                   # Run tests with verbose output
go test ./internal/app             # Test specific package (app layer)
go test ./pkg/agent/react          # Test ReAct implementation

# App-server integration tests: spawn a real rs-gallium and assert on what klein
# renders (skipped without GALLIUM_BIN). Needs no model — gallium's `scripted`
# engine replays a JSON script. See doc/DEVELOPMENT.md for building the binary.
make test-gallium GALLIUM_BIN=/path/to/rs-gallium/target/release/gallium
```

**Code Quality:**
```bash
go fmt ./...                       # Format code
go vet ./...                       # Static analysis
go mod tidy                        # Clean up dependencies
```

## User Configuration

**klein maintains per-user configuration and project data in `$HOME/.klein/` (interactive mode only):**

```
$HOME/.klein/
├── projects/                    # Project-specific data
│   └── {project-name-hash}/    # Each project gets its own directory
│       ├── project_info.txt   # Original project path and metadata
│       ├── tool_results/      # Tool results too large to keep inline (readable by the agent)
│       │   └── {tool-use-id}.txt
│       └── sessions/          # One file per interactive run (see --continue)
│           ├── YYYYMMDDTHHMMSS.ffffff.json
│           └── YYYYMMDDTHHMMSS.ffffff.json.tasks.json   # that session's task list
└── config.json                 # User preferences (future use)
```

**Key Features:**
- **Project Isolation**: Each project gets its own session data and storage (interactive mode only); a task list belongs to its session
- **Fresh-by-Default Sessions**: Each interactive run starts a new session and writes its own file; `klein --continue` (`-c`) resumes the most recently used one (like Claude Code)
- **Safe Directory Names**: Project paths are converted to safe directory names with hash suffixes
- **Mode-Based Persistence**: Interactive mode uses persistent storage, one-shot mode uses in-memory only
- **Clean Project Structure**: No configuration files clutter your project directories
- **Automatic Creation**: User directories are created automatically when first needed (interactive mode only)
- **No Fallbacks**: Always uses `$HOME/.klein/` - no local file fallbacks

**Project Directory Naming:**
Projects are stored in directories using the pattern: `{project-basename}-{path-hash}`
- Example: `/Users/you/dev/my-app` → `my-app-a1b2c3d4/`
- Handles name collisions and special characters safely

**Mode-Specific Behavior:**

**Interactive Mode (`klein` with no arguments):**
- Creates and uses project directories in `$HOME/.klein/projects/`
- Starts a **fresh** conversation each run; `--continue`/`-c` resumes the most recent one
- Every run persists to its own file, so starting fresh never overwrites earlier history
- Keeps each session's task list beside its session file

**One-Shot Mode (`klein "your request"`):**
- Uses in-memory storage only - no project directories created
- No conversation history persistence
- Task lists work but are not saved to disk

**File Mode (`klein -f prompts.txt`):**
- Similar to one-shot mode - no persistence
- Each prompt file execution starts fresh
- Designed for testing and batch processing

## Architecture

This is a Go-based skill-driven coding agent that uses SKILL.md-configured skills with the ReAct (Reason and Act) pattern. It supports multiple LLM backends, secure tool management, and interactive mode. The codebase follows a clean DDD architecture with direct skill execution:

**Core Structure:**
- `klein/main.go` - Application entry point with interactive REPL and `--serve` server mode
- `internal/app/` - Application layer (DDD) with skill execution:
  - `agent.go` - Main Agent handling direct skill execution with thinking channel management
- `internal/config/` - Configuration management:
  - Settings, user configuration, and application preferences
- `internal/infra/` - Infrastructure layer:
  - `filesystem.go` - File system security configuration
- `internal/tool/` - Tool management with security features:
  - `composite_tool_manager.go` - Combines multiple tool managers
  - `filesystem_tool_manager.go` - Secure filesystem tools with read→write semantics
  - `task_tool_manager.go` - Task tracking (`TaskCreate`/`TaskUpdate`); opt-in, list shown via the situation message
  - `web_tool_manager.go` - Web research and fetching tools
- `internal/skill/` - Skill definitions and loading:
  - `skills/*/SKILL.md` - Built-in skill definitions (YAML frontmatter + markdown)
  - Skill loading, parsing, and tool filtering logic
- `internal/sandbox/` - Runs a worker subagent's `Bash` under Seatbelt (macOS) or bubblewrap
  (Linux): no network, writes only to a scratch directory. See `doc/director_worker_design.md`
- `internal/review/` - AI code review support (the `klein review` subcommand):
  - `diff.go` - Unified diff parser + commentable new-side line ranges (validation)
  - `enrich.go` - Annotated diff rendering with ±N context lines read from the checkout
  - `prompt.go` - Review request JSON contract + user prompt builder
  - Review tools live in `internal/tool/review_tool_manager.go` (AddInlineReview/
    AddSummaryReview/FinalizeReview); the `review` skill in `internal/skill/skills/review/`;
    the GHA harness in `.github/actions/ai-review/` posts the result — klein never runs git/gh
  - Design doc: `doc/AI_REVIEW.md`
- `internal/mcp/` - MCP (Model Context Protocol) integration:
  - External tool server integration and management
- `internal/connectrpc/` - Connect-gRPC server exposing the agent via HTTP/2:
  - `server.go` - `AgentServiceHandler` with session management and event translation
  - `start.go` - Server startup with h2c (HTTP/2 cleartext); `StartServer` (blocking) + `StartServerListener` (embedded, returns bound address)
- `internal/gateway/` - Messaging gateway (the `klein claw` subcommand):
  - `gateway.go` - Orchestrator wiring bus, sessions, memory, adapters, Connect client
  - `bus.go` - `MessageBus` decoupling channel adapters from agent routing
  - `session.go` - Per-peer session routing mapped to Connect RPC sessions
  - `memory.go` - MEMORY.md (long-term) and daily notes for persistent context
  - `schedules.go` - Multi-job cron scheduler (reconciling; watches the dynamic schedule store)
  - `config.go` - `GatewayConfig` + `ParseClawConfig` (parses settings.toml's `[claw]` block; derives paths from the shared base dir)
  - `adapter.go` - `Adapter` interface for channel integrations
  - `discord.go` - Discord adapter using `bwmarrin/discordgo`
- `internal/gen/agentv1/` - Generated protobuf + Connect stubs (from `internal/proto/agent.proto`)
- `klein/claw_command.go` - `klein claw` subcommand (embeds the agent server, runs the gateway; `repl` = interactive CLI sharing claw's tools/backend with its own session)
- `pkg/agentserver/` - Standalone app-server (codex-protocol) client; **imports nothing of klein's**, so other Go programs can use it:
  - `runner.go` - `Runner` driving thread/turn lifecycle over JSON-RPC
  - `types.go` - the interfaces a caller supplies: `DynamicTools` (optionally `RichDynamicTools`, for images / structured results), `Observer`, `Approver`, `Logger`, `Dialect` (all optional, all nil-tolerant)
  - `transport.go` / `dynamictools.go` - stdio spawn with env control **or** a TCP dial
    (`Config.Address`, for an app-server running on another machine); dynamic-tool
    registration + callbacks, which run locally whichever transport carried them
  - Boundary is enforced by `TestPackageImportsNothingOfKleins` — klein types belong behind an interface, adapted in `internal/agentbackend`
- `internal/agentbackend/` - klein's side of that client (the `codex`/`appserver` backends):
  - `adapters.go` - klein types → the client's interfaces (`toolHost`, `eventObserver`, `turnRunner`, `backendLogger`)
  - `settings.go` / `backend.go` - settings→`Config` plumbing and the `domain.AgentBackend` implementations
  - `autoapprove.go` - the command allowlist (klein policy, not protocol)
  - `workspace.go` - klein's own Read/Write/Edit/…/Bash offered to the backend as
    dynamic tools (`appserver.workspace_tools`; on by default when dialing, since a
    listening server lends none of its own), plus the approval gate that has to come
    with them
  - `mcpconfig.go` - klein's MCP servers reach a backend two ways. By default they
    are described in `config.mcp_servers` for the backend to launch **itself** —
    which for a dialed server means launching on *that* machine. Naming a server in
    `appserver.proxy_mcp_servers` (`"*"` = all) instead offers its tools as dynamic
    tools, so the server runs here and the backend calls back into klein; that
    server is then omitted from `mcp_servers` so it is not started twice. Opt-in
    because an app-server thread takes its dynamic-tool list once at `thread/start`
    and there is no `ToolSearch` on that path to defer an unused schema
- `pkg/agent/` - Agent domain layer:
  - `domain/` - Domain interfaces and types
  - `react/` - ReAct pattern implementation with thinking channel support
  - `state/` - Message state management and session persistence
- `pkg/message/` - Message handling and thinking stream management
- `pkg/client/` - LLM client implementations and abstractions:
  - `client_factory.go` - `NewLLMClient()` factory + `NewClientWithToolManager()` + `NewStructuredClient[T]()`
  - LLM client implementations (OpenAI, Anthropic, Gemini)

**Key Types:**
- `app.Agent` - Main application service handling direct skill execution with thinking channel management
- `skill.Skill` - SKILL.md-based skill definition with allowed-tools, description, and prompt content
- `tool.CompositeToolManager` - Combines multiple specialized tool managers
- `tool.FileSystemToolManager` - Secure filesystem tools with read→write semantics and allowlist/blacklist
- `tool.TaskToolManager` - Session-scoped task list; rendered into the situation message, never read back by a tool
- `tool.WebToolManager` - Web research and content fetching tools
- `react.ReAct` - Core ReAct implementation with thinking channel support
- `client.ClientWithTool` - Auto-detecting wrapper for native vs text-based tool calling
- `domain.LLM` - Base interface for LLM clients
- `domain.StructuredLLM[T any]` - Generic interface for type-safe structured output
- `domain.ToolManager` - Interface for tool management with security controls
- `state.MessageState` - Session persistence and message management

**Roles, Skills, and Agents:**
A **role** is the startup prompt a session opens with — chosen once via `-r`/`--role`
(default `code`), or fixed by an entry point (`klein claw` → `claw`, `klein review` →
`review`). A **skill** is a task capability reached from inside a session: the model
loads one with `ReadSkill`, the gateway runs one for a message via `/<skill>`, and
`schedules[].skill` picks one for a scheduled turn. An **agent** (subagent) is a
delegate: the model dispatches to one by name with the `Task` tool, and it runs in its
own ReAct loop with its own message state, returning only a final text answer.

Roles and skills use the same frontmatter format and load through the same priority
ladder, but from different directories: `roles/{name}/ROLE.md` vs
`skills/{name}/SKILL.md`. They share one registry at runtime, so `Agent.Invoke`
resolves either without caring which it got; the distinction is enforced where a name
is *selected* (validated against roles, in `validateRole`) or *listed* (roles excluded
from the skill catalog and from `ListScenarios`). Passing a skill to `-r` is an error.

Which of the three a caller may run is decided by **invocation mode**, declared
per definition and chosen by the caller: `startup` (opens a session; shared
state; output to the user), `subagent` (own ReAct loop, fresh state, returns
text to the caller), `inline` (injected into the running context, what
`ReadSkill` does). A file that omits `modes:` inherits the set implied by where
it came from — `roles/` → `[startup]`, `agents/` → `[subagent]`, `skills/` →
`[inline, subagent]` — so `modes:` is only needed to widen. `-r` accepts any
definition permitting `startup`; the `Task` tool accepts any permitting
`subagent` (its listing is curated to agent-kind definitions, but a skill name
works too); `ReadSkill` accepts any permitting `inline`.

Selecting what a session opens on: `-r <name>` (alias `--role`) opens the
session with it, and `/<name> [args]` in the REPL runs one turn with it without
changing the session's own choice. Both accept anything permitting `startup`,
which includes startup-capable *agents* — `-r explore` is valid — so the flag's
name is about the job, not about which directory the file came from. Built-in
REPL commands (`/help`, `/clear`, …) win a name collision, so a definition
cannot make them unreachable.

The `Task` listing is curated rather than exhaustive: it names agents plus any
definition whose frontmatter *declares* `subagent`. Skills inherit that mode by
default and stay dispatchable but unlisted — listing them filled the description
with prose written for a different audience.

Agents are a separate registry with the same ladder but a flat file layout —
`agents/{name}.md`, one file per agent, matching Claude Code's `.claude/agents/`
convention. `plugin.LoadAgents` handles the embedded/personal/project tiers;
plugin-supplied agents are merged on top by `Agent.RegisterPlugins`, which also
indexes them under a scoped `<plugin>:<agent>` name. On a bare-name collision a
built-in or project agent wins outright and the plugin's stays reachable when scoped;
two plugins claiming one name makes it ambiguous and the caller must scope it. The
loaded set is rendered into the `Task` tool's description by `Agent.AgentCatalog`,
which is how the model discovers what it can delegate to.

**Universal + Filtered Tool Architecture:**
- **Universal Tools**: Always available (filesystem, bash, grep) via composite manager
- **Task Tracking**: Opt-in (`tools.task_tracking`, default `deferred`): `TaskCreate`/`TaskUpdate`
  sit in the ToolSearch catalog and load together; once a session has a list, klein renders it
  into the situation message every iteration (ephemeral, cache-friendly, survives compaction).
  The list is session-scoped; subagents keep their own. See `doc/task_management_design.md`
- **Tool Filtering**: Available tools filtered per skill via `allowed-tools` field
- **Security-First Design**: Read→write semantics, directory allowlists, file blacklists
- **Tool Composition**: All tool managers composed at construction, filtered at invoke time per skill
- **One Dispatcher**: `Task` is the only subagent dispatcher; `spawn_agent` was folded into it
- **Background Runs**: `Task(run_in_background: true)` (or `background: true` frontmatter) detaches a
  subagent; `AgentList` / `AgentOutput` / `AgentStop` inspect and cancel it. Runs survive `/clear`
  (work in flight is not conversation state) but not process exit, which cancels them. Transcripts go
  to `<project>/agent_runs/<id>.md`, never into the session file — keeping that noise out of the
  parent's context is the point of backgrounding. Orthogonal to the `klein claw` cron scheduler,
  which owns recurring work rather than one-shot work started from a session.
- **Result Delivery**: a finished run's outcome is prepended to the next session turn as an
  `<agent-notification>` block, drained in `Agent.Invoke` so the REPL, Connect server, and gateway
  all get it without separate wiring. Each run reports exactly once. A bare Enter with results
  waiting drives a turn so they are not stranded.

**Simplified Workflow Architecture:**
1. **Role Selection** → User picks the session's startup prompt via `-r` (validated: a skill name is rejected)
2. **Definition Loading** → Load embedded + project/personal roles (ROLE.md) and skills (SKILL.md) into one registry
3. **Tool Filtering** → Filter composite tool manager based on skill's `allowed-tools` field
4. **Prompt Rendering** → Render SKILL.md content with argument variables
5. **ReAct Execution** → Execute skill with filtered tools and rendered prompt
6. **Thinking Channel** → Stream thinking content via dedicated channel management

**Key Architecture Features:**
- **DDD Layering**: Clean separation with app layer (Agent) managing workflow
- **Event-Driven Architecture**: ReAct agent emits events, app layer handles formatting and display
- **Dependency Injection**: Constructor injection pattern for clean testability and modularity
- **Tool Approval System**: Interactive approval workflow for destructive file operations
- **Embedded + Custom SKILL.md Configuration**: Built-in skills embedded in binary + project/personal custom overrides
- **Universal Tool Foundation**: Core tools always available, filtered per skill via allowed-tools
- **Thinking Channel Management**: Application layer handles thinking stream creation and management
- **Session Persistence**: Project-specific session storage with interactive/one-shot mode separation
- **Security Isolation**: Skill-specific tool access prevents unauthorized operations
- **Template-Based Prompts**: Dynamic prompt generation with variable substitution

## Gateway Architecture (`klein claw`)

The gateway is an OpenClaw-inspired messaging layer that makes the agent
accessible via Discord (and other platforms in the future). It is the `klein
claw` subcommand (not a separate binary). By default it **embeds** the
Connect-gRPC agent server in-process on an ephemeral loopback port; set
`agent_addr` in the `claw` config to dial a remote `klein --serve` instead.

**Default (embedded, single process):**
```
Discord ──► klein claw ──► [in-process Connect-gRPC] ──► agent
                       ◄── streaming events ◄──
```

**Optional (remote agent, two processes):** set `claw.agent_addr` →
`klein claw` dials a separately-run `klein --serve`.

**Running the gateway:**
```bash
# Single command — embeds the agent server, reads the [claw] section of settings.toml
go run ./klein claw

# Isolated second instance (its own base_dir + Discord token)
go run ./klein claw --settings ~/work/settings.toml

# Interactive CLI frontend — shares claw's tools (memory/schedules/MCP) + backend,
# own session; does not start Discord/scheduler. Run alongside the gateway.
go run ./klein claw repl

# Remote-agent split: terminal 1 runs the agent, terminal 2 the gateway (agent_addr set)
go run ./klein --serve -b anthropic
go run ./klein claw
```

**Connect-gRPC Server (`internal/connectrpc/`):**
- `AgentServer` implements `agentv1connect.AgentServiceHandler`
- Each `StartSession` creates an `app.Agent` with its own LLM client via `client.NewLLMClient()`
- `Invoke` sets an external event handler on the Agent, calls `agent.Invoke()`, and translates `events.AgentEvent` into proto `InvokeEvent` stream messages
- Uses h2c (HTTP/2 cleartext) — no TLS needed for same-host communication
- Event translation: `EventTypeThinkingChunk` → `ThinkingDelta`, `EventTypeToolCallStart` → `ToolCall`, `EventTypeToolResult` → `ToolResult`, `EventTypeError` → Error

**Gateway Core (`internal/gateway/`):**
- **MessageBus** — Buffered Go channels (capacity 64) decoupling adapters from agent routing
- **SessionManager** — Per-channel/peer session isolation; calls Connect RPC `StartSession` to create agent sessions on demand
- **MemoryManager** — Reads `<base_dir>/memory/MEMORY.md` (long-term) and `daily/YYYY-MM-DD.md` (daily notes); injects `[MEMORY CONTEXT]...[END MEMORY CONTEXT]` block into user prompts
- **Scheduler** — Multi-job cron scheduler (`schedules.go`): each job fires on a 5-field cron expression in a required timezone, pushes a synthetic `InboundMessage` with a `[SCHEDULED RUN]` preamble, and appends its output to the daily run log (`<base_dir>/memory/runs/YYYY-MM-DD.md`). Live-reloads agent-created jobs from `<base_dir>/schedules.json`. (The legacy interval `heartbeat` is retired.)
- **Clock** — The model has no clock: every gateway prompt starts with a `[CURRENT TIME]` line, and scheduled runs are stamped (and their run log dated) at fire time in the job's own timezone, with the preamble pinning what "today" means. Without it the model inferred today from the newest daily note and drifted behind after every missed night.
- **Base dir** — All gateway state (sessions, memory, schedule store) derives from the shared `base_dir` (top-level in settings.toml, default `~/.klein`), so the CLI's serve-mode tools and the gateway agree on paths; `ParseClawConfig(settings.Claw, baseDir)` fills the derived path fields.
- **Shutdown** — The first SIGINT/SIGTERM starts graceful shutdown and stops intercepting signals, so a second Ctrl-C kills the process; a shutdown still running after 15s dumps all goroutines to stderr and exits 1 (`klein/shutdown.go`). Ctrl-\\ (SIGQUIT) dumps goroutines at any time.
- **Gateway orchestrator** — Wires bus, sessions, memory, scheduler, and adapters; `Run(ctx)` starts everything as goroutines and processes `bus.Inbound` messages

**Discord Adapter (`internal/gateway/discord.go`):**
- Uses `github.com/bwmarrin/discordgo` with WebSocket connection
- Allowlists: guild IDs, channel IDs, user IDs (empty = allow all)
- `MentionOnly` mode for guild channels — only responds when bot is @mentioned
- Strips bot mentions from message text before forwarding
- Splits outbound messages at 2000 chars (Discord limit) on newline boundaries
- Requires `MESSAGE_CONTENT` privileged intent in Discord Developer Portal

**Gateway Configuration (the `[claw]` section of `settings.toml`):**

Paths are NOT set here — sessions/memory/schedules derive from the top-level
`base_dir` (default `~/.klein`). `agent_addr` empty = embedded agent server.

```toml
base_dir = "~/.klein"

[llm]
backend = "anthropic"
model   = "claude-sonnet-5-5"

[claw.discord]
token               = "BOT_TOKEN"
allowed_guild_ids   = ["123"]
allowed_channel_ids = ["456"]
allowed_user_ids    = ["789"]
mention_only        = true

[claw.memory]
max_notes = 30

[[claw.schedules]]
name         = "nightly-memory"
enabled      = true
cron         = "45 23 * * *"
timezone     = "Asia/Tokyo"
prompt       = "今日の runs/ ログと daily ノートをレビューし、発見を今日の daily ノートに要約して保存して。"
skill        = "claw"
silent       = true
channel_type = "discord"
channel_id   = "456"
```

**Claw Skill (`internal/skill/skills/claw/SKILL.md`):**
- Messaging-optimized assistant with memory awareness
- Allowed tools: Read, Write, Edit, LS, Glob, Grep, Bash, WebFetch, WebSearch
- Guidelines: concise responses (<2000 chars), proactive memory updates, daily notes
- `user-invocable: false` — only used by the gateway, not directly by CLI users

**Gateway Commands (Discord `!` prefix):**
- `!clear` — Clear conversation session
- `!skill <name>` — Switch the session's default skill
- `!memory` — Show stored memory content
- `!help` — Show available commands

**Gateway Slash Commands (`/` prefix):**
- `/list` — List available skills (handled by the gateway via the `ListScenarios`
  RPC; no agent invocation)
- `/<skill> [args]` — Run a skill **once** for this message (e.g. `/research-stock 7203`);
  the message is invoked with `Scenario=<skill>` and the session's persistent
  skill is unchanged. If `<skill>` matches no loaded skill, the agent returns
  "skill not found" before any model call and the gateway replies with `/list`
  (no AI response). Parsed in `gateway.go` (`parseSlashCommand`).

**Protobuf + Connect Code Generation:**
- Proto definition: `internal/proto/agent.proto`
- Generated code: `internal/gen/agentv1/` (types) and `internal/gen/agentv1/agentv1connect/` (service stubs)
- Build tool: `buf` with `buf.yaml` + `buf.gen.yaml` at repo root
- Plugins: `protoc-gen-go` (types) + `protoc-gen-connect-go` (Connect stubs)
- Regenerate: `make proto` (or `buf generate`)

**Tool Support:**
The system supports unified tool calling with automatic detection of model capabilities and sophisticated tool schema handling:

**Native Tool Calling:**
- Used by OpenAI and Anthropic Claude
- API-level tool definitions with structured tool_use/tool_result blocks
- More efficient and reliable tool execution
- Automatically detected via `IsToolCapable()` interface method


**Tool Schema Enhancement:**
The system includes comprehensive tool schema handling:
```go
// Enhanced tool descriptions with parameter schemas
toolDesc := fmt.Sprintf("- %s: %s", name, tool.Description())
if len(args) > 0 {
    toolDesc += "\n  Parameters:"
    for _, arg := range args {
        required := ""
        if arg.Required {
            required = " (required)"
        }
        toolDesc += fmt.Sprintf("\n    - %s (%s)%s: %s", 
            arg.Name, arg.Type, required, arg.Description)
    }
} else {
    toolDesc += "\n  Parameters: none"
}
```

**Schema-as-Tool Pattern (Native Tool Calling for Structured Output):**
- Used by tool-capable models for structured output
- Creates a "respond" tool where target schema becomes tool parameters
- Prompt enhancement instructs models to use the "respond" tool
- JSON Schema validation ensures type-safe structured responses

**Capability-Based Design:**

The system uses a **capability-based design** with clean interface segregation:

**Interface Hierarchy:**
- `domain.LLM` - Base interface for basic chat functionality
- `domain.ToolCallingLLM` - Extends LLM with tool calling capabilities  
- `domain.StructuredLLM[T any]` - Extends LLM with type-safe structured output

**Capability Detection:**
Capabilities are determined using Go's type assertion pattern rather than boolean methods:

```go
// Check for tool calling capability  
if toolClient, ok := client.(domain.ToolCallingLLM); ok {
    // Use tool calling methods
    response, err := toolClient.ChatWithToolChoice(ctx, messages, toolChoice)
}

// Check for structured output capability
if structuredClient, ok := client.(domain.StructuredLLM[MyType]); ok {
    // Use structured output methods
    result, err := structuredClient.InvokeStructuredOutput(ctx, messages)
}
```

NOTE: Thinking is not a capability. It's a behavior of model.

**Benefits of Type Assertion Approach:**
- **Type Safety**: Compile-time guarantees that capabilities exist
- **Clean Interfaces**: No redundant boolean methods cluttering interfaces
- **Go Idioms**: Follows standard Go patterns for capability detection
- **Maintainability**: Capabilities are self-documenting through interface compliance

**Available Tools:**

**Universal Tools (always available):**
- **Secure Filesystem**: Read, write, edit files with read→write semantics and security controls
  - `Read` - Read file contents (with timestamp tracking)
  - `Write` - Write content to files (requires prior read, validates timestamps)
  - `LS` - List directory contents (allowlist restricted)
  - `Edit` - Edit files with exact string replacement
- **Bash Execution**: Run shell commands with working directory and timeout controls

**Specialized Tools (skill-specific):**
- **Web Tools**: Web research and content fetching (code, respond skills)
  - `WebFetch` - HTML to markdown conversion for text analysis
  - `WikipediaSearch` - Wikipedia content search
  - `WebSearch` - Web search capabilities
- **MCP Tools**: External tool server integration (when available)
  - `tree_dir`, `get_github_content`, `search_local_files`, etc.

**Tool Binding and Security:**
Tools are bound to the LLM client with skill-specific filtering:
```go
// Agent creates ONE composite of ALL tool managers at construction
// At invoke time, skill's allowed-tools filters the available tools
activeSkill := a.skills[skillName]
filteredTools := activeSkill.FilterTools(a.allToolManagers)

// Bind filtered tools to LLM client
llmWithTools, _ := client.NewClientWithToolManager(a.llmClient, filteredTools)
reactClient := react.NewReAct(llmWithTools, filteredTools, sharedState, situation, maxIterations)
```

**Filtered Tool Manager Pattern:**
```go
// Agent creates ONE composite of ALL tool managers at construction
// At invoke time, skill's allowed-tools filters the available tools
func (a *Agent) Invoke(ctx context.Context, userInput string, skillName string) (message.Message, error) {
    activeSkill := a.skills[skillName]

    // Filter tools based on skill's allowed-tools field
    filteredTools := activeSkill.FilterTools(a.allToolManagers)

    // Create ReAct with filtered tools
    llmWithTools, _ := client.NewClientWithToolManager(a.llmClient, filteredTools)
    reactClient := react.NewReAct(llmWithTools, filteredTools, a.sharedState, situation, maxIterations)
    // ...
}
```

The `ClientWithTool` wrapper automatically detects whether the underlying LLM supports native tool calling via the `IsToolCapable()` method and routes to the appropriate implementation.

**Structured Output with Generics:**
The system provides type-safe structured output using Go generics:

```go
// Create a structured client with type safety
type MyResponse struct {
    Summary string `json:"summary" description:"Brief summary"`
    Steps   []Step `json:"steps" description:"List of steps"`
}

structuredClient, err := NewStructuredClient[MyResponse](baseClient)
// structuredClient is StructuredLLM[MyResponse]

// Get typed results without casting
result, err := structuredClient.InvokeStructuredOutput(ctx, messages)
// result is already typed as MyResponse, no casting needed!

// Access schema with compile-time type safety
mySchema := structuredClient.GetSchema() // Returns MyResponse, not any
```

**Provider-Specific Implementations:**
- **Anthropic**: Uses schema-as-tool pattern with native tool calling
- **OpenAI/Gemini**: Uses native structured output with JSON Schema validation
- **Automatic Detection**: Factory function chooses optimal approach per provider and model capabilities

**Thinking Support:**
Anthropic and OpenAI reasoning models support thinking:
- **Anthropic**: Claude models support ThinkingBlock responses for reasoning visibility
- **Channel Management**: Application layer creates and manages thinking channels
- **Stream Processing via Writer**: Thinking is streamed to an injected `io.Writer` for redirection (REPL, tests, or gRPC).
- **Automatic Detection**: Thinking enabled for capable models via type assertion
- **Debug Visibility**: Provides visible reasoning process for debugging and transparency

**Output System (Writer + Intentions):**
- **Agent Writer**: `Agent` accepts an `io.Writer` and routes thinking output to it.
- **Unified Console Writer**: The global logger console handler is configured to write to the same `io.Writer` (see `NewLoggerWithConsoleWriter` / `SetGlobalLoggerWithConsoleWriter`).
- **Intentions**: Semantic tags (`Intention`) describe Info/Debug logs (e.g., `tool`, `thinking`, `status`). Warn/Error use level only.
- **Console vs File Logs**: Console shows icons inferred from intention; file logs store `intention` as a structured key with no icons.
- **Model-Facing Outputs**: Tool responses sent back to models avoid emojis and use plain PASS/FAIL/ERROR language.

**Domain-Driven Design (DDD) and Dependency Injection (DI):**
The architecture follows DDD principles with clean dependency injection for testability and maintainability:

**DDD Layer Separation:**
- **Domain Layer** (`pkg/agent/domain/`): Core interfaces and business logic (no external dependencies)
- **Infrastructure Layer** (`internal/infra/`): Concrete implementations of repositories and external services
- **Application Layer** (`internal/app/`): Business workflows and use case orchestration
- **Repository Layer** (`internal/repository/`): Data access interface contracts

**Repository Pattern with DI:**
The system uses the repository pattern to abstract filesystem operations and data persistence:

```go
// Domain interface (internal/repository/filesystem.go)
type FilesystemRepository interface {
    ReadFile(ctx context.Context, path string) ([]byte, error)
    WriteFile(ctx context.Context, path string, data []byte, perm fs.FileMode) error
    Stat(ctx context.Context, path string) (fs.FileInfo, error)
    ReadDir(ctx context.Context, path string) ([]fs.DirEntry, error)
    // ... other filesystem operations
}

// Infrastructure implementation (internal/infra/filesystem.go)
type OSFilesystemRepository struct{}

func NewOSFilesystemRepository() repository.FilesystemRepository {
    return &OSFilesystemRepository{}
}
```

**Constructor Injection Examples:**

**FileSystemToolManager with DI:**
```go
type FileSystemToolManager struct {
    fsRepo repository.FilesystemRepository // Injected dependency
    allowedDirectories []string
    workingDir string
    // ... other fields
}

func NewFileSystemToolManager(
    fsRepo repository.FilesystemRepository, 
    config repository.FileSystemConfig, 
    workingDir string,
) *FileSystemToolManager {
    return &FileSystemToolManager{
        fsRepo:             fsRepo, // Injected repository
        allowedDirectories: config.AllowedDirectories,
        workingDir:         workingDir,
        // ... initialization
    }
}
```

**PromptBuilder with DI:**
```go
type PromptBuilder struct {
    buf        []rune
    times      []time.Time
    workingDir string
    fsRepo     repository.FilesystemRepository // Injected dependency
}

func NewPromptBuilder(fsRepo repository.FilesystemRepository, workingDir string) *PromptBuilder {
    return &PromptBuilder{
        buf:        make([]rune, 0, 256),
        times:      make([]time.Time, 0, 256),
        workingDir: workingDir,
        fsRepo:     fsRepo, // Injected repository
    }
}

// File operations use injected repository
func (p *PromptBuilder) highlightAtmarkFiles(input string) string {
    // Uses p.fsRepo.Stat() instead of os.Stat()
    if _, err := p.fsRepo.Stat(context.Background(), fullPath); err == nil {
        return fmt.Sprintf("\033[36m@%s\033[0m", filename) // Cyan highlight
    }
    return match
}
```

**DI Architecture Benefits:**
- **Testability**: Easy to mock repositories for unit testing
- **Modularity**: Clear separation between business logic and infrastructure
- **Flexibility**: Can swap implementations (memory vs filesystem storage)
- **Context Awareness**: All operations support cancellation via context
- **SKILL.md files loaded at startup (embedded + filesystem)**
- **Universal tool manager always created with core capabilities**
- **Tool access filtered per skill via allowed-tools**
- **LLM clients wrapped with filtered tool managers per skill**
- **Agent (app layer) manages thinking channels and session persistence**
- **ReAct (domain layer) handles execution with injected tool managers**
- **No tight coupling between layers**

**Event-Driven Architecture:**
Clean separation between business logic and presentation concerns:

```go
// ReAct agent emits events without knowing about output formatting
r.eventEmitter.EmitEvent(events.EventTypeToolCallStart, events.ToolCallStartData{
    ToolName:  string(toolCall.ToolName()),
    Arguments: r.summarizeToolArgs(toolCall.ToolArguments()),
})

// App layer handles event formatting and output
emitter.AddHandler(func(event events.AgentEvent) {
    writer := s.OutWriter()
    switch event.Type {
    case events.EventTypeToolCallStart:
        if data, ok := event.Data.(events.ToolCallStartData); ok {
            fmt.Fprintf(writer, "🔧 Running tool %s %v\n", data.ToolName, data.Arguments)
        }
    }
})
```

**Event Types:**
- `EventTypeThinkingChunk` - Streaming thinking content
- `EventTypeToolCallStart` - Tool execution begins
- `EventTypeToolResult` - Tool execution complete
- `EventTypeResponse` - Final agent response
- `EventTypeError` - Error conditions

**Tool Approval System:**
Interactive approval workflow for potentially destructive operations:

```go
// Tool approval check in ReAct agent
if toolCall, ok := resp.(*message.ToolCallMessage); ok {
    toolName := string(toolCall.ToolName())
    
    // Only require approval for potentially destructive file operations
    requiresApproval := toolName == "Write" || toolName == "Edit" || toolName == "MultiEdit"
    
    if requiresApproval && !s.autoApprove {
        r.pendingToolCall = toolCall
        r.status = domain.AgentStatusWaitingApproval
        return nil, react.ErrWaitingForApproval
    }
}
```

**Approval Modes:**
- **Interactive**: Prompts user with Yes/Always/No options
- **Auto-approve** (`--auto-approve`, `/auto-approve on|off|status`, `[agent] auto_approve`): approves routine
  work for the session; deny rules and `approval = "always"` still apply. See `doc/CONFIGS.md`
- **Non-Interactive**: Auto-approves with logged notifications in pipe/script mode

**Interactive Mode:**
The application supports two modes:
1. **Interactive Mode (default)**: REPL-style interface with conversation memory
2. **One-shot Mode**: Single command execution when arguments provided

Interactive mode supports built-in slash commands:
- `/help` - Show available commands and usage information
- `/clear` - Clear conversation history and start fresh
- `/auto-approve on|off|status` - Approve routine work without asking, for this session
- `/quit` or `/exit` - Exit interactive mode gracefully

## Message State Management

The system includes sophisticated message state management with intelligent compaction and summary replacement:

**Message Sources:**
Messages are categorized by source for intelligent filtering and management:
- `MessageSourceDefault` - Standard user/assistant messages
- `MessageSourceSituation` - Situation messages (removed after each iteration)
- `MessageSourceSummary` - Conversation summary messages (replaced, not accumulated)

**Summary Replacement Strategy:**
The system maintains at most one summary message in conversation history:
- **Previous Summary Removal**: Old summary messages are automatically removed before creating new ones
- **Intelligent Compaction**: When conversation exceeds 50 messages, older messages are summarized by the LLM
- **Context Preservation**: Recent messages (last 10) are always preserved for immediate context
- **Tool Chain Safety**: Compaction respects tool call/result pairs to maintain API compatibility

**Message Compaction Features:**
- **LLM-Generated Summaries**: Uses the active LLM to create intelligent conversation summaries
- **Vision Content Truncation**: Older images are removed to save tokens while preserving recent visual context
- **Tool Call Preservation**: Never splits tool call/result chains during compaction
- **Safe Split Points**: Finds boundaries that don't break conversation flow or tool interactions
- **Fallback Summaries**: Basic statistical summaries when LLM summarization fails

**Implementation Details:**
```go
// Remove previous summaries before creating new ones
previousSummariesRemoved := state.RemoveMessagesBySource(message.MessageSourceSummary)

// Create new summary with correct source
summaryMsg := message.NewSummarySystemMessage(
    fmt.Sprintf("# Previous Conversation Summary\n%s\n\n# Current Conversation Continues", summary))

// Ensure only one summary exists in history
state.AddMessage(summaryMsg)
```

**Benefits:**
- **Token Efficiency**: Keeps conversation within LLM context limits
- **Context Preservation**: Maintains conversation continuity through intelligent summarization
- **Memory Management**: Prevents memory bloat in long-running sessions
- **API Compatibility**: Maintains tool call/result pairing required by LLM APIs

## SKILL.md System

The system uses SKILL.md files (YAML frontmatter + markdown content) to define skills. Skills are loaded from multiple sources with a priority-based override system.

> **Editing prompts?** Preserve the reason → verify → evaluate loop: state a hypothesis before acting, verify against authoritative evidence, evaluate honestly (weak/single-source evidence is not proof), and report faithfully. This is a deliberate design property — see [doc/DESIGN.md §10](doc/DESIGN.md) before changing skill prompts, `iteration_advisor.go`, or the `/goal` evaluator in `goal.go`.

**Skill Format:**
Each skill is a SKILL.md file containing YAML frontmatter and markdown body:

```markdown
---
name: code
description: Comprehensive coding assistant for all development tasks
allowed-tools:
  - Read
  - Write
  - Edit
  - LS
  - Bash
  - WebFetch
  - WebSearch
argument-hint: "Describe the coding task"
user-invocable: true
---

You are a coding assistant. Help the user with their development task.

User Request: $ARGUMENTS
Working Directory: {{workingDir}}

Instructions:
- Analyze the codebase before making changes
- Write clean, idiomatic code
- Include error handling and tests
```

**Built-in Embedded Roles** (`internal/skill/roles/*/ROLE.md`) — startup prompts:
- `code` - Comprehensive coding assistant for all development tasks (default)
- `cad` - Fusion / KiCad / Blender CAD and EDA work; finds app MCP tools via ToolSearch
- `claw` - Personal AI assistant for messaging platforms with memory (used by the gateway)
- `game` - Plays Call of Dragons through nautilus-mcp's `nautilus_run` commands; hard `tools:` cap (no shell, no file edits)
- `review` - AI code review (used by `klein review`)

**Built-in Embedded Skills** (`internal/skill/skills/*/SKILL.md`) — task capabilities:
`github`, `web`, `report`, `research-stock`, `market-narratives`, `create-skill`

**Built-in Embedded Agents** (`internal/plugin/agents/*.md`) — delegation targets:
- `explore` - Read-only fan-out search; reports `file:line` references, cannot mutate
- `plan` - Read-only architect; returns a step-by-step implementation plan
- `general-purpose` - Catch-all for open-ended multi-step research (inherits all tools)

**Custom Roles, Skills, and Agents:**
Override or extend any of them by placing files in the matching directory:
- `.claude/roles/`, `.claude/skills/`, `.claude/agents/` - Project-specific
- `~/.claude/roles/`, `~/.claude/skills/`, `~/.claude/agents/` - Personal (shared across projects)
  (`~/.agents/…` and `~/.klein/…` are also scanned)

**Priority Order (later overrides earlier):**
1. Built-in embedded (lowest priority)
2. Personal `~/.claude/` → `~/.agents/` → `~/.klein/`
3. Project `.claude/` → `.agents/` (highest priority)

**Frontmatter Fields:**
- `name` - Skill identifier (used for invocation)
- `description` - Human-readable description of the skill
- `allowed-tools` - Legacy tool list; a hard cap on an agent, a preload hint on a role/skill
- `tools` - Hard allowlist enforced in every mode (empty = no cap)
- `preload` - Tools exposed up front in the deferred/ToolSearch view (a hint, not a boundary)
- `modes` - Invocation modes permitted: `startup`, `subagent`, `inline` (default: by file kind)
- `argument-hint` - Hint text shown to user for expected arguments
- `user-invocable` - Whether the skill can be directly invoked by users (default: true)
- `model` - Optional model override for this skill

**Template Variables:**
- `$ARGUMENTS` - The user's full input arguments
- `$0`-`$9` - Positional arguments parsed from user input
- `{{workingDir}}` - Current working directory path

**Tool Filtering via `allowed-tools`:**
The `allowed-tools` frontmatter field controls which tools are available to a skill:
- Empty list or omitted: All tools from the composite manager are available
- Specified list: Only the named tools are available (acts as a whitelist)

**MCP Tool Management:**
- **Graceful Degradation**: If an MCP tool manager is not available, the system prints a warning but continues running with other available tools
- **Tool Isolation**: MCP tools are filtered per skill - only skills whose `allowed-tools` include them get access
- **Backward Compatibility**: Existing skills without explicit `allowed-tools` continue to work with all tools

## Module Information

- Module: `github.com/fpt/klein-cli`
- Go Version: 1.24.4
- Dependencies:
  - `github.com/anthropics/anthropic-sdk-go v1.5.0`
  - `github.com/openai/openai-go/v2 v2.0.2`
  - `google.golang.org/genai v1.81.0`
  - `github.com/chzyer/readline v1.5.1` - Terminal interaction with cursor movement and autocomplete
  - `connectrpc.com/connect` - Connect-gRPC framework (supports Connect, gRPC, and gRPC-Web protocols)
  - `google.golang.org/protobuf` - Protocol Buffers runtime
  - `github.com/bwmarrin/discordgo` - Discord API bindings (WebSocket-based)
  - `golang.org/x/net` - h2c support for HTTP/2 cleartext
  - `github.com/pmenglund/codex-sdk-go` - codex app-server protocol types + JSON-RPC client (used by `pkg/agentserver`)
  - `github.com/BurntSushi/toml` - reads an app-server's config TOML (`internal/agentbackend/appserverconfig.go`)

**`pkg/agentserver` is the one package with a dependency budget.** It is imported
by programs outside this module, so everything it depends on it imposes on them.
Today that is the standard library plus `codex-sdk-go` — 4 non-stdlib packages in
total. Adding a dependency there is a decision about other people's builds; adding
one anywhere else in klein is not.

## Prerequisites

**For Anthropic/Claude:**
- Set `ANTHROPIC_API_KEY` environment variable with your API key
- API key can be obtained from https://console.anthropic.com/

**For OpenAI:**
- Set `OPENAI_API_KEY` environment variable with your API key
- API key can be obtained from https://platform.openai.com/api-keys
- Note: The client auto-detects streaming unsupported errors and permanently disables streaming for the session after the first failure.

**For Google Gemini:**
- Set `GEMINI_API_KEY` environment variable with your API key  
- API key can be obtained from https://makersuite.google.com/app/apikey

## Model Performance

**Anthropic Models:** (Claude 5 — adaptive thinking, steered by `--effort`)
- `claude-sonnet-5-5` - **Default**
- `claude-opus-5-5`
- `claude-fable-5-1` - Most capable
- `claude-haiku-5-5` - Fastest

**OpenAI Models:** (the gpt-6 line — the only OpenAI models klein adopts)
- `gpt-6-luna` - **Default**
- `gpt-6-sol`
- `gpt-6-astra` (no `none` effort; mapped to `low`)
- `gpt-6.1-sol` (no `none` effort; mapped to `low`)
- `gpt-6.1-terra`
- `gpt-6.2-astra`, `gpt-6.2-sol` (no `none` effort; mapped to `low`)
- No model accepts `minimal` (mapped to `none`, then as above); all accept `low` through `max`
- Any other name is passed through unchanged (with a warning), so an unknown model
  fails at the API instead of silently running `gpt-6-luna`

**Google Gemini Models:** (thinking depth via `thinkingLevel`, from `--effort`)
- `gemini-4-carbon` (alias `carbon`) - **Default**; most capable reasoning; 32K output; thinking low/medium/high
- `gemini-4-neon` (alias `neon`) - Fast frontier; 64K output; adds `xhigh` thinking
- `gemini-4-hydrogen` (alias `hydrogen`) - Fast, dependable execution; 64K output; adds `xhigh` thinking
- `gemini-4-argon` (alias `argon`) - Superseded by carbon (Google's docs announce routing to carbon from 2026-12-15); 32K output
- All: tool calls require thought signatures, which klein echoes back. klein pins API version `v1beta` as the conservative choice — v1 also works (override with `GOOGLE_GENAI_API_VERSION`)

`--effort` (`none|minimal|low|medium|high|xhigh|max`) applies to every direct
backend; each client clamps it to what the model accepts. Older model
generations are not special-cased.

## Testing Practices

### Unit Tests
The project has comprehensive unit tests with 99% coverage:

```bash
# Run all tests
go test ./...

# Run with coverage
go test -cover ./pkg/agent/react/

# Run specific test suites
go test -v ./pkg/agent/react/ -run TestReAct_Invoke
```

### Integration Testing
Run these tests to evaluate klein's skill-based system:
NOTE: Use `source .env` to configure API keys.
NOTE: Use `make build` to build binary and always use `./output/klein` to run.

**Skill Testing (One-shot Mode):**
1. **code skill**: `go run klein/main.go "Create a new Go HTTP server with health check endpoint"`
2. **respond skill**: `go run klein/main.go "Explain the difference between channels and mutexes in Go"`

**Security Testing:**
1. **Filesystem Access Control**: Try generating files outside working directory
2. **Read→Write Semantics**: Verify files must be read before writing
3. **Tool Isolation**: Confirm skills without filesystem in allowed-tools can't access filesystem tools
4. **Allowlist Validation**: Test directory access restrictions

**Tool Schema Testing:**
1. **Native Tool Calling**: `go run klein/main.go -b openai "List files and analyze the code"`
2. **Parameter Handling**: Test tools with complex parameter schemas (tree_dir, search_local_files)
3. **Schema Validation**: Verify proper parameter type mapping and validation
4. **Tool Selection**: Test automatic routing for native tool calling based on model capabilities

**Interactive Mode Testing:**
1. **Start Interactive**: `go run klein/main.go`
2. **Terminal Features**: Test arrow keys, cursor movement, command history
3. **Slash Commands**: Test `/help`, `/clear`, `/quit` functionality with tab completion
4. **Multi-turn Conversations**: Test conversation context across skill invocations
5. **Tool Usage**: Test secure filesystem operations vs. default tool usage
6. **State Persistence**: Verify conversation history is maintained across invocations
7. **Message Compaction**: Test automatic summary replacement in long conversations
8. **Skill Loading**: Confirm built-in embedded skills load correctly
9. **Template Rendering**: Verify `$ARGUMENTS`, `$0`-`$9`, `{{workingDir}}` substitution

### Unit Testing Coverage
The project includes comprehensive unit tests for:

**Skill System Testing:**
- SKILL.md loading and parsing
- Template variable substitution
- `allowed-tools` filtering

**Security Feature Testing:**
- FileSystemToolManager read→write semantics
- Directory allowlist enforcement
- File blacklist validation
- Timestamp-based concurrent modification detection

**ReAct Pattern Testing:**
- Message state management with skill context
- Tool call handling across different skills
- Error handling and recovery
- JSON parsing and structured output

**Message State Management Testing:**
- Message source filtering and removal by source type
- Summary replacement (ensuring only 0 or 1 summary exists)
- Conversation compaction with safe split points
- Tool call chain preservation during compaction
- Vision content truncation for token efficiency

**Configuration Testing:**
- Embedded skill loading from internal/skill/
- Skill content rendering and variable substitution
- FileSystem security configuration validation
- Composite tool manager composition

**Tool Schema Testing:**
Comprehensive test suites for tool schema handling:

**Native Tool Schema Testing:**
- "Respond" tool creation with target schemas as parameters
- Schema-as-tool pattern validation
- JSON Schema to API format conversion
- Required fields extraction and handling
- Tool serialization/deserialization for API communication
- Prompt enhancement for tool-based structured output

**Test Coverage Features:**
- Mock tool managers with realistic tool definitions
- Complete flow testing from schema generation to tool execution
- Type safety validation (Go types → JSON Schema → API format)
- Error handling and edge case coverage
- Integration tests with serialization/deserialization
- Parameter schema consistency across different model types

**Integration Testing:**
Tests use mocked dependencies to ensure:
- Clean DDD layer separation (app → domain → infrastructure)
- Universal + specialized tool composition
- Skill-specific tool isolation
- SKILL.md-driven prompt generation
- Secure filesystem access patterns
- Tool schema consistency across different model capabilities
- Proper routing between native tool calling and schema-as-tool patterns
- Thinking channel management and streaming

## Troubleshooting (OpenAI)
- 400 Bad Request with message "Your organization must be verified to stream this model": your account/org cannot use streaming for that model.
  - Auto fallback: the client caches this condition and disables streaming for the rest of the session
  - Use a model and/or account that allows streaming
