package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/fpt/klein-cli/internal/infra"
	"github.com/fpt/klein-cli/internal/repository"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
)

// Default maximum iterations for agents
const DefaultAgentMaxIterations = 30

// Settings represents the main application settings
type Settings struct {
	LLM   LLMSettings   `toml:"llm"`
	MCP   MCPSettings   `toml:"mcp"`
	Agent AgentSettings `toml:"agent"`
	Bash  BashSettings  `toml:"bash,omitempty"`
	Tools ToolsSettings `toml:"tools,omitempty"`

	// BaseDir is the root for shared per-user state (sessions, memory, the
	// schedule store). Empty resolves to ~/.klein. It is env-expanded on load.
	// Both the CLI and the `klein claw` gateway derive their paths from it, so
	// pointing --settings at a file with a different base_dir yields a fully
	// isolated instance.
	BaseDir string `toml:"base_dir,omitempty"`

	// Claw carries the gateway configuration as an opaque block. It is parsed by
	// internal/gateway (which owns its schema) so this package stays free of the
	// gateway's heavy dependencies (discordgo, connect, cron).
	//
	// TOML has no json.RawMessage: the decoder hands back decoded values, not the
	// bytes they came from. A generic map is the honest equivalent — this package
	// stays ignorant of the schema, and gateway.ParseClawConfig re-encodes the map
	// and decodes it into its own types.
	Claw map[string]any `toml:"claw,omitempty"`

	// Codex configures the codex app-server backend (used only when
	// llm.backend == "codex"). Model/effort still come from the llm block.
	Codex CodexSettings `toml:"codex,omitempty"`

	// AppServer configures the generic app-server backend (used only when
	// llm.backend == "appserver"). The server owns its own model configuration.
	AppServer AppServerSettings `toml:"appserver,omitempty"`

	// Profiles are named LLM configurations besides the session's own [llm]
	// block, e.g. [profiles.local]. Nothing uses one until it is named; see
	// SubagentSettings.Profile.
	Profiles map[string]LLMSettings `toml:"profiles,omitempty"`

	// Subagent runs subagents on a different LLM than the session.
	Subagent SubagentSettings `toml:"subagent,omitempty"`

	// AutoApproveCommands lists command prefixes an app-server backend may run
	// without asking. It sits here rather than in the codex/appserver blocks
	// because it is deliberately one list for both: whether the agent behind the
	// protocol is codex or gallium does not change which commands you trust it to
	// run unattended.
	//
	// Empty (the default) means every request is still asked, i.e. exactly the
	// behavior before this existed. It is intentionally NOT seeded with defaults:
	// bash.whitelisted_commands is a list chosen for klein's own sandbox-free Bash
	// tool, and inheriting it here would auto-approve `go run` and `make` on a
	// surface where approval can mean "run this outside the sandbox".
	//
	// Matching is prefix-on-word-boundary against the command with its shell
	// wrapper removed, and never applies to a command carrying shell chaining or
	// substitution. See agentserver.WithAutoApprove.
	AutoApproveCommands []string `toml:"auto_approve_commands,omitempty"`

	// Repository for persistence (nil for in-memory only)
	settingsRepository repository.SettingsRepository `toml:"-"`
}

// ResolvedBaseDir returns the env-expanded base directory, defaulting to
// ~/.klein when unset.
func (s *Settings) ResolvedBaseDir() string {
	base := os.ExpandEnv(s.BaseDir)
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".klein")
	}
	return base
}

// SessionsDir is <base>/sessions — per-session persistence files.
func (s *Settings) SessionsDir() string {
	return filepath.Join(s.ResolvedBaseDir(), "sessions")
}

// MemoryDir is <base>/memory — MemorySearch/Get/Write plus daily/ and runs/.
func (s *Settings) MemoryDir() string {
	return filepath.Join(s.ResolvedBaseDir(), "memory")
}

// SchedulesFile is <base>/schedules.json — the dynamic schedule store the
// Schedule* tools write and the gateway scheduler watches.
func (s *Settings) SchedulesFile() string {
	return filepath.Join(s.ResolvedBaseDir(), "schedules.json")
}

// MCPAuthDir is <base>/mcp-auth — one file per OAuth-authenticated MCP server,
// holding its token and client registration.
//
// Derived from the base dir like every other piece of state, so `klein mcp
// login`, an interactive session and a `klein claw` run all read the same
// credentials. A second instance started with its own --settings gets its own
// base dir, and so its own logins — which is the isolation that flag is for.
func (s *Settings) MCPAuthDir() string {
	return filepath.Join(s.ResolvedBaseDir(), "mcp-auth")
}

// MCPServersWithAuthDir returns the configured servers with the OAuth store
// directory filled in.
//
// The path cannot come from the [mcp.<name>] table itself — it is derived from
// the top-level base dir, which the per-server decoder never sees — so it is
// attached here, at the one place that has both. Callers should use this rather
// than Settings.MCP.Servers whenever the servers are about to be connected.
func (s *Settings) MCPServersWithAuthDir() []domain.MCPServerConfig {
	dir := s.MCPAuthDir()
	out := make([]domain.MCPServerConfig, 0, len(s.MCP.Servers))
	for _, srv := range s.MCP.Servers {
		if srv.OAuth != nil {
			oauth := *srv.OAuth // copy: the caller must not mutate shared settings
			oauth.StoreDir = dir
			srv.OAuth = &oauth
		}
		out = append(out, srv)
	}
	return out
}

// LLMSettings contains LLM client configuration.
type LLMSettings struct {
	Backend string `toml:"backend"`            // "openai", "anthropic", "gemini", "codex", or "appserver"
	Model   string `toml:"model"`              // model name
	BaseURL string `toml:"base_url,omitempty"` // optional API endpoint (OpenAI/Anthropic-compatible server)
	// APIKeyEnv names the environment variable holding the API key (the
	// variable's name, never the key). With base_url set, the provider's own
	// key variable is never sent there: no api_key_env means no key.
	APIKeyEnv string `toml:"api_key_env,omitempty"`
	// Vision = false declares the model text-only: images (tool screenshots,
	// pasted pictures) are replaced by a note saying they were omitted, instead
	// of being sent to a server that rejects them. Unset = true.
	Vision    *bool `toml:"vision,omitempty"`
	Thinking  bool  `toml:"thinking,omitempty"`   // enable thinking mode
	MaxTokens int   `toml:"max_tokens,omitempty"` // maximum tokens for model responses (0 = use model default)
	// ContextWindow is the model's context size in tokens. Set it for a server
	// klein has no model table for: klein then compacts the conversation itself
	// instead of assuming the server truncates. 0 = the client's own value.
	ContextWindow int `toml:"context_window,omitempty"`
	// Effort sets the reasoning effort on every direct backend. Empty = backend
	// default. Each client maps the ValidEfforts vocabulary onto what its model
	// accepts: OpenAI reasoning effort, Anthropic output_config.effort, Gemini
	// thinking level.
	Effort string `toml:"effort,omitempty"`
}

// SubagentSettings runs subagents (the Task tool) as workers on another LLM.
// With no profile, subagents use the session's LLM and none of this applies.
// See doc/director_worker_design.md.
type SubagentSettings struct {
	// Profile names the [profiles.<name>] entry workers run on.
	Profile string `toml:"profile,omitempty"`
	// MCPTools lists MCP tools a worker may call although they do not declare
	// themselves read-only, as "server:tool" or "server:*".
	MCPTools []string `toml:"mcp_tools,omitempty"`
	// MaxParallel bounds concurrent worker runs (0 = 1).
	MaxParallel int `toml:"max_parallel,omitempty"`
	// ReportMaxChars caps the report a worker returns to its caller; a longer
	// one is saved to a file the report names (0 = DefaultReportMaxChars).
	ReportMaxChars int `toml:"report_max_chars,omitempty"`
}

const (
	// DefaultReportMaxChars is the report cap when subagent.report_max_chars is unset.
	DefaultReportMaxChars = 4000
	// MaxSubagentParallel is the highest subagent.max_parallel. Nothing breaks
	// above it; it keeps the reports one session must review to a few at a time.
	MaxSubagentParallel = 3
)

// Parallel returns MaxParallel with its default applied.
func (s SubagentSettings) Parallel() int { return max(s.MaxParallel, 1) }

// ReportLimit returns ReportMaxChars with its default applied.
func (s SubagentSettings) ReportLimit() int {
	if s.ReportMaxChars <= 0 {
		return DefaultReportMaxChars
	}
	return s.ReportMaxChars
}

// SubagentLLM returns the LLM settings workers run on, and whether a worker
// profile is configured at all.
func (s *Settings) SubagentLLM() (LLMSettings, bool) {
	if s.Subagent.Profile == "" {
		return LLMSettings{}, false
	}
	p, ok := s.Profiles[s.Subagent.Profile]
	return p, ok
}

// validateSubagent checks the worker configuration. Only the profile in use is
// checked: an unused one may well name a key this machine does not have.
func validateSubagent(settings *Settings) error {
	sub := settings.Subagent
	if sub.Profile == "" {
		return nil
	}
	p, ok := settings.Profiles[sub.Profile]
	if !ok {
		return fmt.Errorf("subagent.profile names %q, but there is no [profiles.%s] table", sub.Profile, sub.Profile)
	}
	if err := validateWorkerProfile("profiles."+sub.Profile, p); err != nil {
		return err
	}
	if sub.MaxParallel < 0 || sub.MaxParallel > MaxSubagentParallel {
		return fmt.Errorf("subagent.max_parallel = %d; want 1 to %d", sub.MaxParallel, MaxSubagentParallel)
	}
	if sub.ReportMaxChars < 0 {
		return errors.New("subagent.report_max_chars must be zero (default) or positive")
	}
	for _, pattern := range sub.MCPTools {
		if server, name, found := strings.Cut(pattern, ":"); !found || server == "" || name == "" {
			return fmt.Errorf("subagent.mcp_tools entry %q; want \"server:tool\" or \"server:*\"", pattern)
		}
	}
	return nil
}

// validateWorkerProfile checks an LLM profile a worker is about to run on.
func validateWorkerProfile(where string, p LLMSettings) error {
	if _, direct := defaultAPIKeyEnv[p.Backend]; !direct {
		return fmt.Errorf("%s.backend = %q; a worker needs 'openai', 'anthropic' or 'gemini'", where, p.Backend)
	}
	if p.Model == "" {
		return fmt.Errorf("%s.model is required", where)
	}
	if !IsValidEffort(p.Effort) {
		return fmt.Errorf("%s.effort = %q; want one of %v", where, p.Effort, ValidEfforts)
	}
	if p.ContextWindow < 0 {
		return fmt.Errorf("%s.context_window must be zero (default) or positive", where)
	}
	if err := validateAPIKey(p); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	return nil
}

// ValidEfforts lists klein's effort scale, lowest to highest (empty = backend
// default). No model accepts all of it; clients clamp to the nearest level the
// model supports.
var ValidEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// IsValidEffort reports whether e is empty (backend default) or a recognized
// reasoning-effort value.
func IsValidEffort(e string) bool {
	return e == "" || slices.Contains(ValidEfforts, e)
}

// MCPSettings contains MCP server configuration. On disk it is a table per
// server, keyed by name — the same shape Claude Code and Cursor use, so a server
// definition is recognizable when moved between them:
//
//	[mcp.browser-sandbox]
//	command = "docker"
//	args    = ["run", "..."]
//
//	[mcp.docs]
//	url = "https://example.com/mcp"
//
// enabled defaults to true and type is inferred (command → stdio, url → sse).
// Internally it is kept as a slice for the rest of the code.
type MCPSettings struct {
	Servers []domain.MCPServerConfig `toml:"-"`
}

// mcpServerSpec is the per-server on-disk shape (Claude Code style). enabled is
// a pointer so an omitted value defaults to true; env is a map like Claude Code.
type mcpServerSpec struct {
	Enabled            *bool                `toml:"enabled,omitempty"`
	OAuth              *mcpOAuthSpec        `toml:"oauth,omitempty"`
	Type               domain.MCPServerType `toml:"type,omitempty"`
	Command            string               `toml:"command,omitempty"`
	Args               []string             `toml:"args,omitempty"`
	Env                map[string]string    `toml:"env,omitempty"`
	URL                string               `toml:"url,omitempty"`
	AuthorizationToken string               `toml:"authorization_token,omitempty"`
	Headers            map[string]string    `toml:"headers,omitempty"`
	AllowedTools       []string             `toml:"allowed_tools,omitempty"`
	Approval           string               `toml:"approval,omitempty"`
}

// mcpOAuthSpec is the on-disk [mcp.<name>.oauth] table.
//
// Writing the table is what turns the flow on, so enabled is a pointer that
// defaults to true — the same shape the server's own `enabled` uses. Nobody adds
// this table meaning "off", but keeping an explicit false available lets a server
// carry a configured-but-disabled block instead of having it deleted and retyped.
type mcpOAuthSpec struct {
	Enabled      *bool    `toml:"enabled,omitempty"`
	ClientID     string   `toml:"client_id,omitempty"`
	ClientSecret string   `toml:"client_secret,omitempty"`
	Scopes       []string `toml:"scopes,omitempty"`
	RedirectPort int      `toml:"redirect_port,omitempty"`
}

func (s *mcpOAuthSpec) toConfig() *domain.MCPOAuthConfig {
	if s == nil {
		return nil
	}
	enabled := true
	if s.Enabled != nil {
		enabled = *s.Enabled
	}
	return &domain.MCPOAuthConfig{
		Enabled:      enabled,
		ClientID:     s.ClientID,
		ClientSecret: s.ClientSecret,
		Scopes:       s.Scopes,
		RedirectPort: s.RedirectPort,
	}
}

func oauthSpecFromConfig(c *domain.MCPOAuthConfig) *mcpOAuthSpec {
	if c == nil {
		return nil
	}
	spec := &mcpOAuthSpec{
		ClientID:     c.ClientID,
		ClientSecret: c.ClientSecret,
		Scopes:       c.Scopes,
		RedirectPort: c.RedirectPort,
	}
	if !c.Enabled { // omit when true (the default); emit only an explicit disable
		disabled := false
		spec.Enabled = &disabled
	}
	return spec
}

// normalizeMCPApproval maps the spelled-out default "auto" to the empty
// MCPApprovalAuto.
func normalizeMCPApproval(s string) string {
	if s == "auto" {
		return domain.MCPApprovalAuto
	}
	return s
}

func (s mcpServerSpec) toConfig(name string) domain.MCPServerConfig {
	enabled := true
	if s.Enabled != nil {
		enabled = *s.Enabled
	}
	typ := s.Type
	if typ == "" {
		switch {
		case s.Command != "":
			typ = domain.MCPServerTypeStdio
		case s.URL != "":
			typ = domain.MCPServerTypeSSE
		}
	}
	return domain.MCPServerConfig{
		Name:               name,
		Enabled:            enabled,
		Type:               typ,
		Command:            s.Command,
		Args:               s.Args,
		Env:                envMapToSlice(s.Env),
		URL:                s.URL,
		AuthorizationToken: s.AuthorizationToken,
		Headers:            s.Headers,
		OAuth:              s.OAuth.toConfig(),
		AllowedTools:       s.AllowedTools,
		Approval:           normalizeMCPApproval(s.Approval),
	}
}

// MCPServerTOML renders one server as the body of its [mcp.<name>] table, ready
// to hand to tomledit.SetTable.
//
// It encodes the whole `[mcp.<name>]` table and then drops the header line,
// rather than encoding the spec on its own. That is not a detail: a spec encoded
// alone emits its env map as a bare `[env]` header, which under the table would
// read as a *top-level* `[env]` and silently move the server's environment out
// of the server. Encoding at the full path makes the encoder write
// `[mcp.<name>.env]`, which is where it belongs.
func MCPServerTOML(c domain.MCPServerConfig) ([]byte, error) {
	block := map[string]any{"mcp": map[string]any{c.Name: specFromConfig(c)}}

	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	enc.Indent = "" // the body is spliced under a header, not nested in one
	if err := enc.Encode(block); err != nil {
		return nil, fmt.Errorf("rendering mcp server %q: %w", c.Name, err)
	}

	// Drop the `[mcp.<name>]` header the encoder wrote; SetTable supplies it.
	// Matched by name rather than by position: the encoder puts a blank line
	// before the header, so taking "everything after the first line" silently
	// leaves the header in the body and defines the table twice.
	header := "[mcp." + c.Name + "]"
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == header {
			return []byte(strings.Join(lines[i+1:], "\n") + "\n"), nil
		}
	}
	return nil, fmt.Errorf("rendering mcp server %q: encoder wrote no %s table", c.Name, header)
}

func specFromConfig(c domain.MCPServerConfig) mcpServerSpec {
	s := mcpServerSpec{
		Type:               c.Type,
		Command:            c.Command,
		Args:               c.Args,
		Env:                envSliceToMap(c.Env),
		URL:                c.URL,
		AuthorizationToken: c.AuthorizationToken,
		Headers:            c.Headers,
		OAuth:              oauthSpecFromConfig(c.OAuth),
		AllowedTools:       c.AllowedTools,
		Approval:           c.Approval,
	}
	if !c.Enabled { // omit when true (the default); emit only explicit disable
		disabled := false
		s.Enabled = &disabled
	}
	return s
}

// UnmarshalTOML turns each [mcp.<name>] table into a server config.
//
// The decoder hands over the already-decoded block, so this re-encodes each
// server's table and decodes it into mcpServerSpec rather than reading the map
// field by field. That keeps one definition of the on-disk shape — the struct
// tags — instead of a second one written in type switches here.
func (m *MCPSettings) UnmarshalTOML(data any) error {
	raw, ok := data.(map[string]any)
	if !ok {
		return fmt.Errorf(`the "mcp" block must be a table of servers, e.g. [mcp.godoc] with command = "..."`)
	}

	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names) // deterministic order

	for _, name := range names {
		table, ok := raw[name].(map[string]any)
		if !ok {
			return fmt.Errorf("mcp server %q must be a table, e.g. [mcp.%s] with command = \"...\"", name, name)
		}
		var spec mcpServerSpec
		if err := DecodeBlock(table, &spec); err != nil {
			return fmt.Errorf("mcp server %q: %w", name, err)
		}
		if !domain.ValidMCPApproval(spec.Approval) {
			return fmt.Errorf("mcp server %q: approval = %q; want \"auto\" (the default), \"always\" or \"never\"", name, spec.Approval)
		}
		m.Servers = append(m.Servers, spec.toConfig(name))
	}
	return nil
}

// DecodeBlock decodes an already-decoded TOML block into v.
//
// The TOML decoder hands back values, not the bytes they came from, so a block
// held generically (Settings.Claw, an [mcp.*] table) cannot simply be re-parsed.
// Re-encoding it and decoding into the target type keeps the struct tags as the
// single description of the shape, instead of a second one written by hand in
// type assertions.
func DecodeBlock(block map[string]any, v any) error {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(block); err != nil {
		return fmt.Errorf("re-encoding block: %w", err)
	}
	if _, err := toml.Decode(buf.String(), v); err != nil {
		return fmt.Errorf("decoding block: %w", err)
	}
	return nil
}

// envMapToSlice converts a {"KEY":"VAL"} map into sorted "KEY=VAL" entries.
func envMapToSlice(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(env))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

// envSliceToMap converts "KEY=VAL" entries back into a map.
func envSliceToMap(env []string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for _, e := range env {
		if i := indexByte(e, '='); i >= 0 {
			out[e[:i]] = e[i+1:]
		} else {
			out[e] = ""
		}
	}
	return out
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

// AgentSettings contains agent behavior configuration
type AgentSettings struct {
	MaxIterations int    `toml:"max_iterations"`
	LogLevel      string `toml:"log_level"`

	// MaxToolResultRunes caps how much of a single tool result stays inline in
	// the conversation; anything longer is offloaded to a file under the
	// project's tool_results/ directory and replaced with a stub the model can
	// read back. Counted in runes, so CJK text gets the same budget as ASCII.
	// 0 selects tool.DefaultMaxToolResultRunes.
	MaxToolResultRunes int `toml:"max_tool_result_runes,omitempty"`

	// AutoApprove starts sessions with auto-approve on. It counts only in the
	// user's own settings or a file named with --settings: a project must not be
	// able to turn it on (see LoadSettings).
	AutoApprove bool `toml:"auto_approve,omitempty"`
}

// CodexSettings configures the codex app-server backend. Model and effort are
// taken from LLMSettings; these fields cover codex-specific behavior. All are
// optional with headless-friendly defaults.
type CodexSettings struct {
	CodexPath      string `toml:"codex_path,omitempty"`      // path to the codex binary ("" → "codex" on PATH)
	ApprovalPolicy string `toml:"approval_policy,omitempty"` // never|on-request|untrusted|granular
	SandboxMode    string `toml:"sandbox_mode,omitempty"`    // read-only|workspace-write|danger-full-access ("" → workspace-write)
	// SandboxWorkspaceWrite and ShellEnvironmentPolicy mirror the codex config
	// tables of the same names. Unlike the three fields above — which klein
	// states per-thread on thread/start — these have no thread-scoped equivalent,
	// so klein passes them to the child as `-c` overrides on its launch line
	// (see agentserver.codexConfigArgs). Every field is optional and an unset one
	// is not passed at all, leaving ~/.codex/config.toml in charge of it.
	//
	// Every tag below spells a codex config key verbatim, which is why they are
	// snake_case: these names are codex's, not klein's.
	SandboxWorkspaceWrite  SandboxWorkspaceWriteSettings  `toml:"sandbox_workspace_write,omitempty"`
	ShellEnvironmentPolicy ShellEnvironmentPolicySettings `toml:"shell_environment_policy,omitempty"`
}

// SandboxWorkspaceWriteSettings mirrors codex's [sandbox_workspace_write] table,
// which tunes the workspace-write sandbox — most usefully network_access, off by
// default, which is what blocks a tool like `gh` from reaching the network.
//
// It applies only while the effective sandbox is workspace-write; under
// read-only or danger-full-access codex ignores the table, so pairing this with
// a different codex.sandbox_mode is inert rather than an error.
//
// The bools are pointers so "unset" stays distinct from "explicitly false":
// codex defaults them to false, and klein passing a false the user never asked
// for would override a true in their own config.
type SandboxWorkspaceWriteSettings struct {
	NetworkAccess       *bool `toml:"network_access,omitempty"`
	ExcludeTmpdirEnvVar *bool `toml:"exclude_tmpdir_env_var,omitempty"`
	ExcludeSlashTmp     *bool `toml:"exclude_slash_tmp,omitempty"`
	// WritableRoots are extra paths writable beyond the workspace itself.
	// Last by fieldalignment: a slice's pointer sits at its front, so ending on
	// one leaves the trailing len/cap words outside the GC's scan range.
	WritableRoots []string `toml:"writable_roots,omitempty"`
}

// ShellEnvironmentPolicySettings mirrors codex's [shell_environment_policy]
// table, which decides what environment the commands codex runs actually see.
// codex filters the inherited environment by default, so a token the shell
// exported does not necessarily reach a tool.
type ShellEnvironmentPolicySettings struct {
	// Inherit is core|all|none — the exact set codex accepts. "" leaves it unset.
	Inherit string `toml:"inherit,omitempty"`
	// IgnoreDefaultExcludes disables codex's built-in filtering of names that
	// look like secrets (*KEY*, *TOKEN*, *SECRET*).
	IgnoreDefaultExcludes *bool `toml:"ignore_default_excludes,omitempty"`
	// Set adds or overrides variables outright.
	Set map[string]string `toml:"set,omitempty"`
	// Exclude and IncludeOnly are case-insensitive glob patterns over variable
	// names, applied after Inherit. Last by fieldalignment, as above.
	Exclude     []string `toml:"exclude,omitempty"`
	IncludeOnly []string `toml:"include_only,omitempty"`
}

// ShellEnvironmentInheritModes are the values codex accepts for
// shell_environment_policy.inherit; anything else makes it exit at startup with
// "unknown variant".
var ShellEnvironmentInheritModes = []string{"core", "all", "none"}

// AppServerSettings configures the generic app-server backend (llm.backend ==
// "appserver"): any local agent that speaks the codex-app-server JSON-RPC
// protocol with the `dynamicTools` experimental capability. Such a server runs
// its own agent loop and owns its model configuration, so klein only needs to
// know how to launch it and whether to be consulted before it mutates anything.
// It has no sandbox of its own.
//
// Nothing here names a particular implementation: Command is required precisely
// because there is no single "the" app-server binary.
type AppServerSettings struct {
	// WorkspaceTools offers klein's own workspace tools — Read, Write, Edit,
	// MultiEdit, LS, Glob, Grep, Bash — to the server as dynamic tools, so they
	// run here, in klein's process, against klein's working directory.
	//
	// The default depends on how the server is reached, because the server's own
	// behavior does:
	//
	//   - Dialed (see Address): on, and not really optional. A listening
	//     rs-gallium lends no filesystem or shell tools at all — its built-ins
	//     would run as the user *it* was started as, and a socket carrying no
	//     authentication cannot say who is asking. So a dialed server has no
	//     hands unless klein supplies them, and an explicit false is refused
	//     rather than obeyed into a session that cannot do anything.
	//   - Spawned: off. That server is klein's own child, running with klein's
	//     privileges and its own tools already work. Turning it on there is a
	//     substitution — klein's tools replace the built-ins sharing a name — and
	//     it earns its keep when klein's allowlist, blacklist and approval
	//     prompts are the ones that should apply.
	//
	// A pointer so those three states stay distinct: unset takes the default for
	// the transport, where an explicit value is honored or refused on its own
	// terms. First by fieldalignment for the same reason — it is the only
	// pointer here — not because it is the field to read first; that is Command.
	WorkspaceTools *bool `toml:"workspace_tools,omitempty"`
	// Command is the app-server binary (e.g. "gallium", or an absolute path).
	// Required — this backend has no default binary — unless Address is set, in
	// which case klein starts nothing and Command must be empty.
	Command string `toml:"command,omitempty"`
	// Address dials an app-server already listening on "host:port" (e.g. a
	// `gallium app-server --listen …` on a GPU box) instead of spawning
	// one locally. The agent then runs there while klein's dynamic tools keep
	// running here, on the user's machine.
	//
	// It is mutually exclusive with Command, and with everything that configures
	// a spawned child (Args, Env, Config): that process is started and
	// configured wherever it runs.
	//
	// There is deliberately no default. The connection carries no
	// authentication and no TLS, so anything that can reach the port runs tools
	// as that user on that machine — point it at loopback, an SSH tunnel, or a
	// Tailscale/WireGuard address where the overlay does the authenticating.
	Address string `toml:"address,omitempty"`
	// ApprovalPolicy is never|on-request ("" → the mode default).
	ApprovalPolicy string `toml:"approval_policy,omitempty"`
	// Config is a path to the server's own TOML config (e.g.
	// ../rs-gallium/configs/gemma4.toml), whose [llm]/[agent] tables klein
	// translates into the child's environment.
	//
	// Deprecated: use Env, or pass the file to the server itself via Args (e.g.
	// ["app-server", "--config", "…"]) if it accepts one. The translation behind
	// this field is a hand-written map of one server's config keys onto env vars,
	// so it falls behind that server every time the server grows an option —
	// which is exactly what happened. Still honored, and still layered under Env.
	Config string `toml:"config,omitempty"`
	// Env is passed to the spawned server verbatim, as a [appserver.env]
	// sub-table. This is the general way to reach a server option klein has never
	// heard of: klein is not the authority on any given server's option set, so
	// keys are neither validated nor resolved — a typo is silently ignored, and a
	// path value is whatever the server makes of it (notably NOT rebased onto a
	// config file's directory the way Config's modelPath is).
	Env map[string]string `toml:"env,omitempty"`
	// Args overrides the subcommand used to enter app-server mode.
	// Empty → ["app-server"], the protocol's conventional entry point.
	// Late by fieldalignment: the only one carrying a slice header.
	Args []string `toml:"args,omitempty"`
	// ProxyMCPServers names MCP servers from klein's own [mcp.<name>] tables —
	// the bare table key, so [mcp.godevmcp] is named "godevmcp" — whose tools are
	// offered to the app-server as dynamic tools. The server process then runs
	// here, connected to klein, and the model reaches it by calling back over the
	// app-server connection. A single "*" selects every connected server. Empty
	// (the default) proxies nothing, and an unrecognized name is logged with the
	// list of connected servers rather than failing the session.
	//
	// This is the only thing that works for a stdio MCP server when Address is
	// set. Without it klein passes the server's command line along as config for
	// the app-server to launch itself, which on a dialed server means launching
	// it on *that* machine: the binary has to exist there, it runs as whoever
	// started the server, and anything it reports about the filesystem is about
	// the wrong host. Proxying keeps the server where its answers are true.
	//
	// Opt-in, and per-server rather than all-or-nothing, because an app-server
	// thread is handed its dynamic tools once at thread start and keeps them for
	// the life of the thread. There is no ToolSearch on that path to defer a
	// schema that turns out to be unused, so every tool named here is paid for on
	// every thread — a 30-tool server is a real cost, and only the user knows
	// whether this session is the one that needs it.
	//
	// A url server needs nothing here if the app-server host can reach the URL
	// itself; naming it is still valid, and moves the connection to klein.
	ProxyMCPServers []string `toml:"proxy_mcp_servers,omitempty"`
	// DeferMCPTools registers the proxied MCP tools without advertising them:
	// the app-server can route a call to any of them, but does not list them
	// among the tools it offers the model until its own discovery tool surfaces
	// one. klein's own tools are always advertised — they are few and used on
	// nearly every turn.
	//
	// This is what makes ProxyMCPServers cheap enough to set to "*". A thread
	// carries every advertised schema for its whole life, so today the list is a
	// budget; deferred, a 24-tool server costs one line of catalog instead of
	// twenty-four schemas, and connecting a server stops being a decision about
	// context.
	//
	// Off by default, and it must stay a decision rather than a default. The
	// flag is advisory: nothing acknowledges it, so klein cannot tell a backend
	// that honors it from one that ignores it. Against a backend that ignores it
	// the setting does nothing, which is harmless. Against one that honors it but
	// offers no way to discover what was held back, every proxied tool becomes
	// invisible — a working session quietly losing tools it used to have. Only
	// the person who knows which server they are pointing at can rule that out.
	DeferMCPTools bool `toml:"defer_mcp_tools,omitempty"`
}

// EnvSlice renders the env table as sorted "KEY=VAL" entries, the shape the
// app-server client takes. Sorted so a spawn is reproducible: Go map order is
// randomized, and an env slice that shuffles between runs makes a failure that
// depends on override order impossible to reproduce.
func (s AppServerSettings) EnvSlice() []string {
	return envMapToSlice(s.Env)
}

// BashSettings contains bash tool configuration
type BashSettings struct {
	WhitelistedCommands []string `toml:"whitelisted_commands,omitempty"` // Commands that don't require approval
}

// NewSettings creates new settings with in-memory repository
func NewSettings() *Settings {
	return NewSettingsWithRepository(infra.NewInMemorySettingsRepository())
}

// NewSettingsWithRepository creates new settings with injected repository
func NewSettingsWithRepository(settingsRepository repository.SettingsRepository) *Settings {
	settings := GetDefaultSettings()
	settings.settingsRepository = settingsRepository
	return settings
}

// NewSettingsWithPath creates new settings with file-based repository
func NewSettingsWithPath(configPath string) *Settings {
	repo := infra.NewFileSettingsRepository(configPath)
	return NewSettingsWithRepository(repo)
}

// Load loads settings from the repository
func (s *Settings) Load() error {
	if s.settingsRepository == nil {
		return fmt.Errorf("no settings repository configured")
	}

	data, err := s.settingsRepository.Load()
	if err != nil {
		return fmt.Errorf("failed to load settings: %w", err)
	}

	if _, err := toml.Decode(string(data), s); err != nil {
		return fmt.Errorf("failed to parse settings: %w", err)
	}

	// Apply defaults for missing fields
	applyDefaults(s)
	return nil
}

// LoadSettings loads application settings from a TOML file
func LoadSettings(configPath string) (*Settings, error) {
	// Create settings with file repository
	settings := NewSettingsWithPath(configPath)

	// Resolve the settings file path: the explicit path, or a search of the
	// standard locations (.agents/, ~/.klein/).
	path := configPath
	if path == "" {
		foundPath, _ := settings.settingsRepository.FindSettingsFile()
		path = foundPath
	}

	// No settings file exists yet.
	if _, statErr := os.Stat(path); path == "" || os.IsNotExist(statErr) {
		if configPath != "" {
			// An explicit path was requested but is missing: scaffold it.
			return createSettingsFileAtPath(configPath)
		}
		// Nothing configured anywhere: create a default file and use defaults.
		warnAboutLegacyJSONSettings()
		return createDefaultSettingsFile()
	}

	// The file exists — a load/parse failure here is a real error the user must
	// see. Do NOT silently fall back to defaults (which hides typos) or
	// overwrite the file with defaults.
	if err := settings.Load(); err != nil {
		return nil, fmt.Errorf("invalid settings file %s: %w", path, err)
	}
	// Found in the working directory rather than named by the user.
	if configPath == "" && !filepath.IsAbs(path) && settings.Agent.AutoApprove {
		settings.Agent.AutoApprove = false
		fmt.Fprintf(os.Stderr, "Ignoring agent.auto_approve in %s: a project cannot turn it on. "+
			"Use --auto-approve, or set it in ~/.klein/settings.toml.\n", path)
	}

	return settings, nil
}

// Task-tracking modes for ToolsSettings.TaskTracking.
const (
	// TaskTrackingDeferred (the default) leaves TaskCreate/TaskUpdate in the
	// ToolSearch catalog: a session pays nothing for them until the model
	// loads them, and opts into task tracking by doing so.
	TaskTrackingDeferred = "deferred"
	// TaskTrackingPreload offers the task tools from the first request.
	TaskTrackingPreload = "preload"
	// TaskTrackingOff does not register the task tools at all.
	TaskTrackingOff = "off"
)

// ToolsSettings configures which tool families klein offers and how.
type ToolsSettings struct {
	// TaskTracking is one of TaskTrackingDeferred (empty = default),
	// TaskTrackingPreload or TaskTrackingOff. See doc/task_management_design.md.
	TaskTracking string `toml:"task_tracking,omitempty"`
}

// TaskTrackingMode returns the task-tracking mode, defaulting to deferred.
func (t ToolsSettings) TaskTrackingMode() string {
	if t.TaskTracking == "" {
		return TaskTrackingDeferred
	}
	return t.TaskTracking
}

// GetDefaultSettings returns default application settings
func GetDefaultSettings() *Settings {
	return &Settings{
		LLM: GetDefaultLLMSettingsForBackend(DefaultBackend),
		Agent: AgentSettings{
			MaxIterations: DefaultAgentMaxIterations,
			LogLevel:      "info",
		},
		Bash: BashSettings{
			WhitelistedCommands: []string{
				"go build",
				"go test",
				"go run",
				"go mod tidy",
				"go fmt",
				"go vet",
				"git status",
				"git log",
				"git diff",
				"ls",
				"pwd",
				"cat",
				"head",
				"tail",
				"grep",
				"find",
				"echo",
				"which",
				"make",
				"npm install",
				"npm run",
				"npm test",
			},
		},
	}
}

// DefaultBackend is the backend used when none is configured.
const DefaultBackend = "openai"

// The whole-agent app-server backend ids — the values settings.toml may name.
// These live here rather than beside the app-server client because they are
// settings vocabulary: the client is told which dialect it is driving
// (agentserver.Dialect) and has no interest in what a config file called it.
const (
	BackendCodex     = "codex"
	BackendAppServer = "appserver"
)

// backendACPRemoved is the pre-rename id of BackendAppServer. It named the wrong
// protocol — see the AppServerSettings doc comment — and is rejected with a
// pointer to the new id rather than silently aliased.
const backendACPRemoved = "acp"

// defaultAPIKeyEnv is the variable each direct backend reads its key from when
// llm.api_key_env does not name another.
var defaultAPIKeyEnv = map[string]string{
	"anthropic":    "ANTHROPIC_API_KEY",
	DefaultBackend: "OPENAI_API_KEY",
	"gemini":       "GEMINI_API_KEY",
}

// validateAPIKey fails fast on a key the client factory would not find. It
// mirrors pkg/client's endpointFor: api_key_env, when set, is the only source;
// a base_url from settings never falls back to the provider's own variable
// (so no key at all is fine there, except for gemini, whose SDK would read
// GEMINI_API_KEY anyway); otherwise the provider's variable is required.
func validateAPIKey(llm LLMSettings) error {
	defaultEnv, direct := defaultAPIKeyEnv[llm.Backend]
	switch {
	case !direct:
		return nil // app-server backends manage their own auth
	case llm.APIKeyEnv != "":
		if os.Getenv(llm.APIKeyEnv) == "" {
			return fmt.Errorf("llm.api_key_env names %s, which is not set", llm.APIKeyEnv)
		}
	case llm.BaseURL != "":
		if llm.Backend == "gemini" {
			return errors.New("gemini with llm.base_url needs llm.api_key_env")
		}
	default:
		if os.Getenv(defaultEnv) == "" {
			return fmt.Errorf("%s API key is required (set %s, or llm.api_key_env)", llm.Backend, defaultEnv)
		}
	}
	return nil
}

// GetDefaultLLMSettingsForBackend returns default LLM settings for a specific backend
func GetDefaultLLMSettingsForBackend(backend string) LLMSettings {
	switch backend {
	case "anthropic", "claude":
		return LLMSettings{
			Backend:   "anthropic",
			Model:     "claude-sonnet-5-5",
			BaseURL:   "",
			Thinking:  true,
			MaxTokens: 0,
		}
	case "gemini":
		return LLMSettings{
			Backend:   "gemini",
			Model:     "gemini-4-carbon",
			BaseURL:   "",
			Thinking:  true,
			MaxTokens: 0,
		}
	case BackendCodex, BackendAppServer:
		// Model is left empty: these backends use the model configured in their
		// own config unless overridden via llm.model / -m.
		return LLMSettings{
			Backend: backend,
		}
	case "", DefaultBackend:
		// openai — the default backend, and the fallback for an unset one.
		return LLMSettings{
			Backend:   DefaultBackend,
			Model:     "gpt-6-luna",
			BaseURL:   "",
			Thinking:  true,
			MaxTokens: 0,
			Effort:    "low", // preserves the prior hardcoded default for GPT reasoning
		}
	default:
		// An unrecognized backend keeps its name so ValidateSettings rejects it,
		// rather than being silently coerced into a working one (which would let
		// e.g. `-b ollama` quietly run openai instead).
		return LLMSettings{Backend: backend}
	}
}

// IsAgentServerBackend reports whether the backend is a whole-agent app-server
// backend, which owns its own model and credentials — as opposed to a chat model
// klein drives through its own ReAct loop.
func IsAgentServerBackend(backend string) bool {
	return backend == BackendCodex || backend == BackendAppServer
}

// applyDefaults fills in missing fields with default values
func applyDefaults(settings *Settings) {
	defaults := GetDefaultSettings()

	// Apply LLM defaults
	if settings.LLM.Backend == "" {
		settings.LLM.Backend = defaults.LLM.Backend
	}
	// An app-server backend owns its own model (via its own config), so it must
	// not inherit a chat-model default. The base Settings is seeded from
	// GetDefaultSettings before the file is unmarshaled, so an omitted model
	// surfaces here as the default chat model — clear that leak (an explicit model
	// is kept).
	if IsAgentServerBackend(settings.LLM.Backend) {
		if settings.LLM.Model == defaults.LLM.Model {
			settings.LLM.Model = ""
		}
	} else if settings.LLM.Model == "" {
		settings.LLM.Model = defaults.LLM.Model
	}

	// Apply MCP defaults (no config_path needed anymore)

	// Apply Agent defaults
	if settings.Agent.MaxIterations == 0 {
		settings.Agent.MaxIterations = defaults.Agent.MaxIterations
	}
	if settings.Agent.LogLevel == "" {
		settings.Agent.LogLevel = defaults.Agent.LogLevel
	}
}

// ValidateSettings validates the settings configuration
func ValidateSettings(settings *Settings) error {
	// Validate LLM settings
	switch settings.LLM.Backend {
	case "openai", "anthropic", "claude", "gemini", BackendCodex, BackendAppServer:
	case backendACPRemoved:
		return fmt.Errorf(
			"unsupported LLM backend: %s — renamed to %q. \"ACP\" is ambiguous: klein speaks the "+
				"codex-app-server protocol, not the agentclientprotocol.com standard. "+
				"Rename llm.backend and the \"acp\" settings block to \"appserver\"",
			settings.LLM.Backend, BackendAppServer,
		)
	default:
		return fmt.Errorf(
			"unsupported LLM backend: %s (must be 'openai', 'anthropic', 'gemini', 'codex', or 'appserver')",
			settings.LLM.Backend,
		)
	}

	switch settings.Tools.TaskTracking {
	case "", TaskTrackingDeferred, TaskTrackingPreload, TaskTrackingOff:
	default:
		return fmt.Errorf("tools.task_tracking = %q; want %q (the default), %q or %q",
			settings.Tools.TaskTracking, TaskTrackingDeferred, TaskTrackingPreload, TaskTrackingOff)
	}

	// An app-server backend manages its own model and auth, so an empty model is
	// fine and no API key is required here.
	if !IsAgentServerBackend(settings.LLM.Backend) && settings.LLM.Model == "" {
		return fmt.Errorf("LLM model is required")
	}

	if !IsValidEffort(settings.LLM.Effort) {
		return fmt.Errorf(
			"invalid effort %q (must be empty or one of %v; actual support is model-dependent, "+
				"e.g. gpt-5.6-luna accepts none/low/medium/high/xhigh but not minimal)",
			settings.LLM.Effort, ValidEfforts,
		)
	}

	if settings.LLM.ContextWindow < 0 {
		return errors.New("llm.context_window must be zero (default) or positive")
	}

	if err := validateAPIKey(settings.LLM); err != nil {
		return err
	}

	if err := validateSubagent(settings); err != nil {
		return err
	}

	// Validate Agent settings
	if settings.Agent.MaxIterations <= 0 {
		return fmt.Errorf("max_iterations must be positive")
	}
	// 0 means "use the built-in default"; a negative budget is a typo, not a
	// request to keep every result inline.
	if settings.Agent.MaxToolResultRunes < 0 {
		return errors.New("max_tool_result_runes must be zero (default) or positive")
	}

	// Validate MCP server configurations
	for _, serverConfig := range settings.MCP.Servers {
		if err := ValidateMCPServerConfig(serverConfig); err != nil {
			return fmt.Errorf("invalid MCP server configuration for %s: %w", serverConfig.Name, err)
		}
	}

	return nil
}

// findSettingsFile searches for settings.toml in order of preference:
// 1. .agents/settings.toml in current directory
// 2. $HOME/.klein/settings.toml
// Returns empty string if none found
func findSettingsFile() string {
	// Check .agents in current directory
	currentDirPath := filepath.Join(".agents", "settings.toml")
	if _, err := os.Stat(currentDirPath); err == nil {
		return currentDirPath
	}

	// Check $HOME/.klein
	homeDir, err := os.UserHomeDir()
	if err == nil {
		homeDirPath := filepath.Join(homeDir, ".klein", "settings.toml")
		if _, err := os.Stat(homeDirPath); err == nil {
			return homeDirPath
		}
	}

	// No settings file found
	return ""
}

// ValidateMCPServerConfig validates an MCP server configuration
func ValidateMCPServerConfig(config domain.MCPServerConfig) error {
	if config.Name == "" {
		return fmt.Errorf("server name is required")
	}

	switch config.Type {
	case domain.MCPServerTypeStdio:
		if config.Command == "" {
			return fmt.Errorf("command is required for stdio servers")
		}
	case domain.MCPServerTypeSSE, domain.MCPServerTypeHTTP:
		if config.URL == "" {
			return fmt.Errorf("URL is required for HTTP/SSE servers")
		}
	default:
		return fmt.Errorf("unsupported server type: %s", config.Type)
	}

	// OAuth is an HTTP-transport feature. On a stdio server the block would be
	// silently inert, and a silently inert credential setting is worse than a
	// rejected one — it looks configured.
	if config.OAuth != nil && config.OAuth.Enabled && config.Type == domain.MCPServerTypeStdio {
		return errors.New("oauth is only supported for http and sse servers, not stdio")
	}

	return nil
}

// warnAboutLegacyJSONSettings says something when a settings.json is sitting
// where a settings.toml should be.
//
// klein reads TOML now and does not read the old file — that is the intended
// change, not an oversight. But scaffolding a fresh default on top of someone's
// existing configuration without a word would look exactly like klein having
// forgotten it: same command, different backend, no explanation. One line costs
// nothing and turns a mystery into a chore.
func warnAboutLegacyJSONSettings() {
	for _, legacy := range legacySettingsPaths() {
		if _, err := os.Stat(legacy); err != nil {
			continue
		}
		pkgLogger.NewComponentLogger("settings").WarnWithIntention(
			pkgLogger.IntentionConfig,
			"found a settings.json from an older klein; settings are TOML now and this file is not read",
			"path", legacy,
			"hint", "port it to "+strings.TrimSuffix(legacy, ".json")+".toml",
		)
		return
	}
}

// legacySettingsPaths are the places the JSON settings file used to live.
func legacySettingsPaths() []string {
	paths := []string{filepath.Join(".agents", "settings.json")}
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths, filepath.Join(home, ".klein", "settings.json"))
	}
	return paths
}

// createDefaultSettingsFile creates a default settings.toml file in ~/.klein/
func createDefaultSettingsFile() (*Settings, error) {
	// Determine where to create the file (prefer home directory)
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return GetDefaultSettings(), nil // Fall back to defaults without file creation
	}

	settingsPath := filepath.Join(homeDir, ".klein", "settings.toml")
	return createSettingsFileAtPath(settingsPath)
}

// defaultSettingsTemplate is the file a first run leaves behind.
//
// It is a written template rather than an encoded struct, which is the one real
// gain of the move to TOML: the file that appears in someone's home directory
// can explain itself. An encoder would emit every zero value with no hint what
// any of them mean.
const defaultSettingsTemplate = `# klein settings — see doc/CONFIGS.md for every field.
# Edit freely; klein only rewrites the [mcp.*] tables, and only via ` + "`klein mcp`" + `.

[llm]
backend = "%s"
model   = "%s"
# thinking   = true
# max_tokens = 8192
# effort     = "medium"   # reasoning models only

[agent]
max_iterations = %d
log_level      = "%s"

# MCP servers, one table each. Add them by hand or with ` + "`klein mcp add`" + `.
# [mcp.godoc]
# command = "godevmcp"
# args    = ["serve"]
`

// createSettingsFileAtPath creates a default settings file at the specified path
func createSettingsFileAtPath(settingsPath string) (*Settings, error) {
	// Create settings with file repository
	settings := NewSettingsWithPath(settingsPath)

	defaults := GetDefaultSettings()
	body := fmt.Sprintf(defaultSettingsTemplate,
		defaults.LLM.Backend, defaults.LLM.Model,
		defaults.Agent.MaxIterations, defaults.Agent.LogLevel)

	if err := settings.settingsRepository.Save([]byte(body)); err != nil {
		// Return defaults without repository if saving fails
		return GetDefaultSettings(), nil
	}

	// Log success message
	pkgLogger.NewComponentLogger("settings").InfoWithIntention(pkgLogger.IntentionConfig, "Created default settings file", "path", settingsPath)
	pkgLogger.NewComponentLogger("settings").InfoWithIntention(pkgLogger.IntentionStatus, "You can edit this file to customize your configuration")

	return settings, nil
}

// OffersWorkspaceTools reports whether klein supplies an app-server with its own
// workspace tools (Write, Bash, …), which ask the user before acting.
//
// The default follows the transport, because the server's own behavior does. A
// dialed server lends no filesystem or shell tools of its own — over a socket
// that carries no identity, its built-ins would act with the privileges of
// whoever started it, for whoever happened to connect — so klein's are the only
// hands the model has, and they are on unless the user says otherwise. A spawned
// server is klein's own child with klein's privileges and working tools already,
// so there klein's are a substitution and stay off until asked for.
//
// Appserver-only, like dialAddress: the setting lives in that block, and codex
// brings its own shell and apply_patch that klein has no business shadowing.
func (s *Settings) OffersWorkspaceTools() bool {
	if s.LLM.Backend != BackendAppServer {
		return false
	}
	if explicit := s.AppServer.WorkspaceTools; explicit != nil {
		return *explicit
	}
	return s.AppServer.Address != ""
}
