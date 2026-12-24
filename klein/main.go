package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/fpt/klein-cli/internal/agentbackend"
	"github.com/fpt/klein-cli/internal/app"
	"github.com/fpt/klein-cli/internal/config"
	connectserver "github.com/fpt/klein-cli/internal/connectrpc"
	"github.com/fpt/klein-cli/internal/console"
	"github.com/fpt/klein-cli/internal/infra"
	"github.com/fpt/klein-cli/internal/mcp"
	"github.com/fpt/klein-cli/internal/permission"
	pluginpkg "github.com/fpt/klein-cli/internal/plugin"
	"github.com/fpt/klein-cli/internal/skill"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agentserver"
	client "github.com/fpt/klein-cli/pkg/client"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
	"github.com/fpt/klein-cli/pkg/message"
)

// stringSliceFlag implements flag.Value for repeatable --plugin arguments.
type stringSliceFlag []string

func (s *stringSliceFlag) String() string     { return strings.Join(*s, ", ") }
func (s *stringSliceFlag) Set(v string) error { *s = append(*s, v); return nil }

// defaultRole is the definition a session opens with when none is named.
const defaultRole = "code"

// validateRole rejects a -r that cannot open a session, before any expensive
// setup (LLM client, MCP servers) happens. Membership is by declared mode, not
// by file kind, so an agent that permits startup — explore, plan — passes here
// too; "role" is the name the flag goes by, not a restriction to ROLE.md.
//
// Naming a skill is the mistake worth catching: skills and roles share a
// registry and a prompt format, so "klein -r report" would otherwise start
// perfectly happily on a prompt that was never meant to open a session.
func validateRole(name, workingDir string, skillDirs []string) error {
	defs, err := loadAllDefinitions(workingDir, skillDirs)
	if err != nil {
		return err
	}
	if d, ok := defs[name]; ok {
		if d.Permits(skill.ModeStartup) {
			return nil
		}
		// The name exists; say what it actually is rather than "unknown".
		return fmt.Errorf("%q cannot start a session — it permits: %s (startup: %s)",
			name, strings.Join(d.ModeNames(), ", "),
			strings.Join(skill.NamesPermitting(defs, skill.ModeStartup), ", "))
	}
	return fmt.Errorf("unknown role %q (startup: %s)",
		name, strings.Join(skill.NamesPermitting(defs, skill.ModeStartup), ", "))
}

// loadAllDefinitions loads roles, skills, and agents into one map, matching
// what the running agent resolves against. Validation has to see all three now
// that any of them may declare startup mode.
func loadAllDefinitions(workingDir string, skillDirs []string) (skill.DefinitionMap, error) {
	defs, err := skill.LoadRolesAndSkills(workingDir, skillDirs...)
	if err != nil {
		return nil, fmt.Errorf("failed to load roles/skills: %w", err)
	}
	agents, err := pluginpkg.LoadAgents(workingDir)
	if err != nil {
		return nil, fmt.Errorf("failed to load agents: %w", err)
	}
	for name, ag := range agents {
		if _, clash := defs[name]; !clash {
			defs[name] = ag
		}
	}
	return defs, nil
}

// resolveStringFlag returns the first non-empty value, so aliases for one
// setting can be listed in precedence order.
func resolveStringFlag(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// flagWasSet reports whether the user gave the named flag, whatever its value.
func flagWasSet(name string) bool {
	set := false
	flag.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func printUsage() {
	fmt.Println("klein - AI-powered coding agent with role-based startup and skill-based tools")
	fmt.Println()
	fmt.Println("A role is the startup prompt a session opens with (-r). A skill is a task")
	fmt.Println("capability used within a session, reached by the model as it works.")
	fmt.Println()
	fmt.Println("Available Roles:")
	fmt.Println("  code                    Comprehensive coding assistant (default)")
	fmt.Println("  cad                     Fusion / KiCad / Blender CAD and EDA work")
	fmt.Println("  claw                    Messaging assistant (used by `klein claw`)")
	fmt.Println("  review                  AI code review (used by `klein review`)")
	fmt.Println()
	fmt.Println("-r also accepts an agent that permits startup mode (explore, plan,")
	fmt.Println("general-purpose), which opens the session on that agent's prompt.")
	fmt.Println()
	fmt.Println("Roles and skills are loaded from:")
	fmt.Println("  Built-in (embedded)     Bundled with the binary")
	fmt.Println("  .claude/roles|skills/   Project-specific")
	fmt.Println("  ~/.claude/roles|skills/ Personal (all projects)")
	fmt.Println()
	fmt.Println("Examples:")
	fmt.Println("  klein                                    # Interactive mode, fresh session (code role)")
	fmt.Println("  klein -r cad                             # Interactive mode in the cad role")
	fmt.Println("  klein -c                                 # Interactive mode, resume the most recent session")
	fmt.Println("  klein \"Create a HTTP server\"             # One-shot mode (code role)")
	fmt.Println("  klein -b anthropic \"Analyze this code\"   # Use Anthropic backend")
	fmt.Println("  klein -f prompts.txt                     # Multi-turn from file (no memory)")
	fmt.Println("  klein -v \"Debug this issue\"              # Enable verbose debug logging")
	fmt.Println("  klein -l                                 # Show conversation history")
	fmt.Println("  klein --json-schema '{\"type\":\"object\",...}' \"...\"  # Structured output (inline schema)")
	fmt.Println("  klein --json-schema schema.json \"...\"               # Structured output (schema file)")
	fmt.Println("  klein --skills ./myskills                # Load extra SKILL.md definitions")
	fmt.Println("  klein --no-context                       # Start with no inherited context at all")
	fmt.Println()
}

func main() {
	ctx := context.Background()

	// Subcommands are handled before flag parsing (flag treats them as a prompt).
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		os.Exit(runMCPCommand(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "claw" {
		os.Exit(runClawCommand(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "review" {
		os.Exit(runReviewCommand(os.Args[2:]))
	}

	// Define command line flags
	backend := flag.String("b", "", "LLM backend (openai, anthropic, gemini, codex, or appserver)")
	backendLong := flag.String("backend", "", "LLM backend (openai, anthropic, gemini, codex, or appserver)")
	var model = flag.String("m", "", "Model name to use")
	var modelLong = flag.String("model", "", "Model name to use")
	var effort = flag.String("effort", "",
		"Reasoning effort for reasoning-capable models (none|minimal|low|medium|high|xhigh|max)")
	var workdir = flag.String("workdir", "", "Working directory")
	var settingsPath = flag.String("settings", "", "Path to settings file")
	// Empty defaults, not defaultRole: with a default on both spellings each one
	// is always "set", so the first-non-empty rule below could never see which
	// the user actually passed — the bug that used to make --role a no-op
	// whenever -r carried its default. defaultRole is applied after resolution.
	roleFlag := flag.String("r", "", "Role to open the session with (its startup prompt)")
	roleFlagLong := flag.String("role", "", "Alias for -r")
	showLog := flag.Bool("l", false, "Print conversation message history and exit")
	showLogLong := flag.Bool("log", false, "Print conversation message history and exit")
	continueSession := flag.Bool("c", false, "Resume this project's most recent session (default: start fresh)")
	continueSessionLong := flag.Bool("continue", false,
		"Resume this project's most recent session (default: start fresh)")
	var promptFile = flag.String("f", "", "File containing multi-turn prompts separated by '----' (no memory between turns)")
	var verbose = flag.Bool("v", false, "Enable verbose logging (debug level)")
	var verboseLong = flag.Bool("verbose", false, "Enable verbose logging (debug level)")
	var allowedTools = flag.String("allowed-tools", "", "Comma-separated list of allowed tools (overrides skill's allowed-tools)")
	var jsonSchema = flag.String("json-schema", "", "Inline JSON Schema string or path to a schema file; constrains the response to that schema (one-shot, no tools)")
	var serve = flag.Bool("serve", false, "Start Connect-gRPC server mode for gateway integration")
	var serveAddr = flag.String("serve-addr", ":50051", "Connect server listen address")
	var sessionsDir = flag.String("sessions-dir", "", "Directory for per-session persistence files (default: <base_dir>/sessions/)")
	var memoryDir = flag.String("memory-dir", "", "Directory for memory files used by MemorySearch/MemoryGet/MemoryWrite tools (serve mode; defaults to <base_dir>/memory/)")
	var schedulesFile = flag.String("schedules-file", "", "JSON file backing the ScheduleCreate/List/Delete tools (serve mode; defaults to <base_dir>/schedules.json)")
	autoApproveFlag := flag.Bool("auto-approve", false,
		"Approve routine work without asking, for this session (/auto-approve off turns it off again)")
	var help = flag.Bool("h", false, "Show this help message")
	var helpLong = flag.Bool("help", false, "Show this help message")
	noContext := flag.Bool("no-context", false,
		"Open the session with no inherited context: no AGENTS.md/CLAUDE.md, no .claude history import, no .klein memory")
	var skillDirs stringSliceFlag
	flag.Var(&skillDirs, "skills",
		"Directory of <name>/SKILL.md definitions to load, above the built-in and .claude/.agents ladder (repeatable).")
	var pluginPaths stringSliceFlag
	flag.Var(&pluginPaths, "plugin", "Path to a Claude Code plugin directory (repeatable). Loads commands/, agents/, skills/, and .mcp.json from that plugin.")
	var pluginMarketplace = flag.String("plugin-marketplace", "", "Path to a directory containing .claude-plugin/marketplace.json — every plugin listed there is loaded.")

	// Custom usage function
	flag.Usage = func() {
		printUsage()
		fmt.Println("Flags:")
		flag.PrintDefaults()
	}

	// Parse flags
	flag.Parse()

	// Handle help flag
	if *help || *helpLong {
		flag.Usage()
		return
	}

	// Resolve long/short flag conflicts (prefer the one that was set)
	resolvedBackend := resolveStringFlag(*backend, *backendLong)
	resolvedModel := resolveStringFlag(*model, *modelLong)
	resolvedRole := strings.ToLower(resolveStringFlag(*roleFlag, *roleFlagLong))
	if resolvedRole == "" {
		resolvedRole = defaultRole
	}
	resolvedShowLog := *showLog || *showLogLong
	resolvedVerbose := *verbose || *verboseLong
	// --log prints the conversation history, which can only mean the session it
	// would resume — on a fresh one there is nothing to print.
	resolvedContinue := *continueSession || *continueSessionLong || resolvedShowLog

	// Get remaining arguments as the command
	args := flag.Args()

	// Load settings
	settings, err := config.LoadSettings(*settingsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		fmt.Fprintln(os.Stderr, "Fix the settings file (or pass --settings <path>) and try again.")
		os.Exit(1)
	}

	// Initialize structured logger based on settings
	logLevel := settings.Agent.LogLevel
	if resolvedVerbose {
		logLevel = "debug"
	}
	// Everything that streams goes through the gate, the console log included.
	out := console.NewGate(os.Stdout)
	pkgLogger.SetGlobalLoggerWithConsoleWriter(pkgLogger.LogLevel(logLevel), out)
	logger := pkgLogger.NewLoggerWithConsoleWriter(pkgLogger.LogLevel(logLevel), out)

	if resolvedVerbose {
		logger.DebugWithIntention(pkgLogger.IntentionStatistics, "Verbose logging enabled", "log_level", logLevel)
	}

	// Override settings with command line arguments
	if resolvedBackend != "" {
		if resolvedModel == "" {
			settings.LLM = config.GetDefaultLLMSettingsForBackend(resolvedBackend)
		} else {
			backendDefaults := config.GetDefaultLLMSettingsForBackend(resolvedBackend)
			settings.LLM = backendDefaults
			settings.LLM.Model = resolvedModel
		}
	} else if resolvedModel != "" {
		settings.LLM.Model = resolvedModel
	}

	if flagWasSet("auto-approve") {
		settings.Agent.AutoApprove = *autoApproveFlag
	}
	if *serve && *autoApproveFlag {
		fmt.Fprintln(os.Stderr, "Error: --auto-approve is for a session, not for --serve")
		os.Exit(1)
	}
	autoApprove := permission.NewAutoApprove(settings.Agent.AutoApprove)

	// Apply --effort override last so it wins over backend defaults.
	if *effort != "" {
		settings.LLM.Effort = strings.ToLower(*effort)
	}

	// Validate settings
	if err := config.ValidateSettings(settings); err != nil {
		logger.Error("Settings validation failed", "error", err)
		os.Exit(1)
	}

	// Create LLM client based on settings
	llmClient, err := client.NewLLMClient(settings.LLM)
	if err != nil {
		logger.Error("Failed to create LLM client", "error", err)
		os.Exit(1)
	}

	// Determine working directory
	workingDirectory := *workdir
	if workingDirectory != "" {
		if _, err := os.Stat(workingDirectory); err != nil {
			logger.Error("Working directory does not exist",
				"directory", workingDirectory, "error", err)
			os.Exit(1)
		}
		fmt.Printf("Working directory: %s\n", workingDirectory)
	} else {
		workingDirectory = "."
	}

	// A --skills path is explicit user intent, so a typo is an error rather than
	// a directory that silently contributes nothing. The conventional ladder
	// keeps skipping its own missing entries, which is what makes it a ladder.
	for _, d := range skillDirs {
		if info, statErr := os.Stat(d); statErr != nil || !info.IsDir() {
			fmt.Fprintf(os.Stderr, "Error: --skills %s is not a directory\n", d)
			os.Exit(1)
		}
	}

	// Roles are resolved against the working directory, so this has to wait for
	// it — but it still runs before the LLM client and MCP servers are built, so
	// a typo costs nothing.
	if roleErr := validateRole(resolvedRole, workingDirectory, skillDirs); roleErr != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", roleErr)
		os.Exit(1)
	}

	// Load plugins. Plugin MCP servers are merged into settings.MCP.Servers
	// before MCP initialisation so plugin tools are available alongside
	// settings-defined servers. Commands/agents/skills are merged into the
	// agent after construction via RegisterPlugins.
	loadedPlugins := loadPluginsFromFlags(*pluginMarketplace, pluginPaths, logger)
	for _, p := range loadedPlugins {
		settings.MCP.Servers = append(settings.MCP.Servers, p.MCPServers...)
	}

	// Initialize MCP integration if any servers are enabled
	var mcpIntegration *mcp.Integration
	if hasEnabledMCPServers(settings.MCP.Servers) {
		fmt.Println("Initializing MCP Integration...")
		mcpIntegration = initializeMCP(ctx, settings, logger)
		if mcpIntegration != nil {
			defer mcpIntegration.Close()
		}
	}

	// Create shared FilesystemRepository instance
	fsRepo := infra.NewOSFilesystemRepository()

	// Initialize the agent
	skipSessionRestore := (*promptFile != "")
	isInteractiveMode := len(args) == 0 && *promptFile == ""

	mcpToolManagers := make(map[string]domain.ToolManager)
	if mcpIntegration != nil {
		toolManager := mcpIntegration.GetToolManager()
		serverNames := mcpIntegration.ListServers()
		for _, serverName := range serverNames {
			mcpToolManagers[serverName] = toolManager
		}
	}

	// Handle Connect-gRPC server mode
	if *serve {
		// Register memory tools (serve mode only). Default to the shared base
		// dir's memory directory so MemorySearch/MemoryGet/MemoryWrite work out
		// of the box for the gateway; override with --memory-dir.
		memDir := *memoryDir
		if memDir == "" {
			memDir = settings.MemoryDir()
		}
		mcpToolManagers["memory"] = tool.NewMemoryToolManager(memDir)
		logger.Info("Memory tools enabled", "dir", memDir)

		// Register schedule tools, backed by the dynamic schedule store. Defaults
		// to <base_dir>/schedules.json — the same file the gateway scheduler
		// watches — so ScheduleCreate/List/Delete work out of the box.
		schedFile := *schedulesFile
		if schedFile == "" {
			schedFile = settings.SchedulesFile()
		}
		mcpToolManagers["schedule"] = tool.NewScheduleToolManager(schedFile)
		logger.Info("Schedule tools enabled", "file", schedFile)

		// Session persistence defaults to <base_dir>/sessions.
		sessDir := *sessionsDir
		if sessDir == "" {
			sessDir = settings.SessionsDir()
		}

		// Whole-agent backend (codex/appserver): one shared app-server process for all sessions (headless).
		backendRunner, startErr := agentbackend.Start(
			ctx, settings, workingDirectory, logger, agentbackend.RunnerOptions{
				ApprovalPolicy: agentserver.ApprovalNever,
				ProxiedTools:   proxiedMCPTools(mcpIntegration, settings),
			},
		)
		if startErr != nil {
			logger.Error("Failed to start agent backend", "error", startErr)
			os.Exit(1)
		}
		var agentBackend domain.AgentBackend
		if backendRunner != nil {
			agentBackend = agentbackend.NewSharedBackend(backendRunner)
			defer backendRunner.Close()
		}

		logger.Info("Starting Connect-gRPC server", "addr", *serveAddr)
		if serveErr := connectserver.StartServer(
			ctx, *serveAddr, settings, mcpToolManagers, logger, sessDir, agentBackend,
		); serveErr != nil {
			logger.Error("Server failed", "error", serveErr)
			os.Exit(1)
		}
		return
	}

	// Whole-agent backend for interactive/one-shot CLI (plain `klein -b codex` or `-b appserver`).
	// Only the interactive REPL prompts for approvals; one-shot/file mode is headless.
	// agentbackend.Select returns nil for every backend that needs no external process, so the factory just
	// runs the ReAct loop as usual.
	proxiedTools := proxiedMCPTools(mcpIntegration, settings)
	backendOpts := agentbackend.RunnerOptions{
		ApprovalPolicy: agentserver.ApprovalNever,
		ProxiedTools:   proxiedTools,
		AutoApprove:    autoApprove,
	}
	if isInteractiveMode {
		// auto_approve_commands answers the allowlisted requests before the prompt
		// ever reaches the terminal; everything else still asks.
		approver := agentbackend.WithAutoApprove(
			settings.AutoApproveCommands, logger, newTerminalApprover(settings.LLM.Backend, out))
		backendOpts = agentbackend.RunnerOptions{
			ApprovalPolicy: agentserver.ApprovalOnRequest,
			Approver:       approver,
			ProxiedTools:   proxiedTools,
			AutoApprove:    autoApprove,
		}
	}

	a, cleanup, err := app.NewAgentWithOptions(ctx, app.AgentOptions{
		Settings:           settings,
		WorkingDir:         workingDirectory,
		MCPToolManagers:    mcpToolManagers,
		Logger:             logger,
		Out:                out,
		FsRepo:             fsRepo,
		SkipSessionRestore: skipSessionRestore,
		IsInteractiveMode:  isInteractiveMode,
		ContinueSession:    resolvedContinue,
		LLMClient:          llmClient,
		AgentBackend:       agentbackend.Select(settings, logger, backendOpts),
		SkipContext:        *noContext,
		SkillDirs:          skillDirs,
		AutoApprove:        autoApprove,
	})
	if err != nil {
		logger.Error("Failed to create agent", "error", err)
		os.Exit(1)
	}
	defer cleanup()

	// Register loaded plugins with the agent so its skill catalog, command
	// dispatcher, and agent loader can see them.
	if len(loadedPlugins) > 0 {
		a.RegisterPlugins(loadedPlugins)
		fmt.Printf("Loaded %d plugin(s) — type / to discover commands.\n", len(loadedPlugins))
	}

	// Apply allowed-tools override if specified
	if *allowedTools != "" {
		tools := strings.Split(*allowedTools, ",")
		for i := range tools {
			tools[i] = strings.TrimSpace(tools[i])
		}
		a.SetAllowedToolsOverride(tools)
	}

	// Handle special command line options
	if resolvedShowLog {
		conversationHistory := a.GetConversationPreview(1000)
		if conversationHistory != "" {
			fmt.Println("Conversation History:")
			fmt.Println(strings.Repeat("=", 60))
			fmt.Print(conversationHistory)
			fmt.Println(strings.Repeat("=", 60))
		} else {
			fmt.Println("No conversation history found.")
		}
		return
	}

	// Show which skill is being used
	fmt.Printf("Using role: %s\n", resolvedRole)

	// Handle multi-turn prompt file if specified
	if *promptFile != "" {
		executeMultiTurnFile(ctx, a, *promptFile, resolvedRole)
		return
	}

	// JSON Schema mode: bypass skill/agent system, emit raw JSON to stdout.
	if *jsonSchema != "" {
		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, "Error: --json-schema requires a prompt argument")
			os.Exit(1)
		}
		executeWithSchema(ctx, llmClient, strings.Join(args, " "), *jsonSchema)
		return
	}

	// Determine if we should run in interactive mode or one-shot mode
	if len(args) > 0 {
		userInput := strings.Join(args, " ")
		executeCommand(ctx, a, userInput, resolvedRole)
	} else {
		app.StartInteractiveMode(ctx, a, resolvedRole)
	}
}

func executeCommand(ctx context.Context, a *app.Agent, userInput string, skillName string) {
	fmt.Print("\n")

	var response message.Message
	var err error

	// One-shot input starting with `/` is dispatched as a plugin command if
	// it resolves; otherwise it falls through to a normal chat turn (which
	// is the right behaviour for free-form user prompts that happen to start
	// with /).
	if strings.HasPrefix(strings.TrimSpace(userInput), "/") {
		name, cmdArgs := app.SplitSlashCommand(userInput)
		if cmd, ambiguous := a.ResolveCommand(name); cmd != nil {
			response, err = a.InvokeCommand(ctx, cmd, cmdArgs, skillName)
		} else if ambiguous {
			fmt.Fprintf(os.Stderr, "Command %q is ambiguous; use /<plugin>:%s.\n", name, name)
			os.Exit(1)
		} else {
			response, err = a.Invoke(ctx, userInput, skillName)
		}
	} else {
		response, err = a.Invoke(ctx, userInput, skillName)
	}

	if err != nil {
		fmt.Printf("Command execution failed: %v\n", err)
		os.Exit(1)
	}

	w := a.OutWriter()
	model := a.GetLLMClient().ModelID()
	app.WriteResponseHeader(w, model, false)
	fmt.Fprintln(w, response.Content())
	printTokenUsage(a.GetLLMClient())
	printRunUsage(a)
}

func executeMultiTurnFile(ctx context.Context, a *app.Agent, filePath string, skillName string) {
	content, err := os.ReadFile(filePath)
	if err != nil {
		fmt.Printf("Failed to read prompt file '%s': %v\n", filePath, err)
		os.Exit(1)
	}

	prompts := strings.Split(string(content), "----")
	if len(prompts) == 0 {
		fmt.Printf("No prompts found in file '%s'\n", filePath)
		os.Exit(1)
	}

	fmt.Printf("Executing %d turns from file: %s\n", len(prompts), filePath)
	fmt.Printf("Each turn will use skill: %s (memory preserved between turns)\n\n", skillName)

	for i, prompt := range prompts {
		prompt = strings.TrimSpace(prompt)
		if prompt == "" {
			continue
		}

		fmt.Printf("Turn %d/%d:\n", i+1, len(prompts))
		fmt.Printf("Prompt: %s\n", prompt)
		fmt.Print("\n")

		response, err := a.Invoke(ctx, prompt, skillName)
		if err != nil {
			fmt.Printf("Turn %d failed: %v\n", i+1, err)
			continue
		}

		w := a.OutWriter()
		model := a.GetLLMClient().ModelID()
		app.WriteResponseHeader(w, model, false)
		fmt.Fprintln(w, response.Content())
		fmt.Fprintf(w, "%s\n\n", strings.Repeat("-", 60))
		printTokenUsage(a.GetLLMClient())
		printRunUsage(a)
	}

	fmt.Println("All turns completed.")
}

// executeWithSchema performs a one-shot structured output call using the provided
// JSON Schema. schemaArg may be an inline JSON string or a file path — inline is
// tried first; if it is not valid JSON the value is treated as a path.
// The agent/skill system is bypassed; the raw JSON result is written to stdout.
func executeWithSchema(ctx context.Context, llm domain.LLM, prompt string, schemaArg string) {
	var schema map[string]any

	// Try inline JSON first (matches Claude Code's --json-schema behaviour).
	if err := json.Unmarshal([]byte(schemaArg), &schema); err != nil {
		// Not valid JSON — treat as a file path.
		schemaBytes, readErr := os.ReadFile(schemaArg)
		if readErr != nil {
			fmt.Fprintf(os.Stderr, "Error: %q is neither valid JSON nor a readable file: %v\n", schemaArg, readErr)
			os.Exit(1)
		}
		if err := json.Unmarshal(schemaBytes, &schema); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %q is not valid JSON: %v\n", schemaArg, err)
			os.Exit(1)
		}
	}

	result, err := client.InvokeWithSchema(ctx, llm, prompt, schema)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	out, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to format result: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(string(out))
}

// printTokenUsage prints a [usage] line to stderr if the client exposes token usage.
// The line is written to stderr so it does not pollute stdout output parsing in tests.
// Format: [usage] input=N output=N total=N cached=N
func printTokenUsage(llm domain.LLM) {
	provider, ok := llm.(domain.TokenUsageProvider)
	if !ok {
		return
	}
	usage, ok := provider.LastTokenUsage()
	if !ok {
		return
	}
	fmt.Fprintf(os.Stderr, "[usage] input=%d output=%d total=%d cached=%d cache_creation=%d\n",
		usage.InputTokens, usage.OutputTokens, usage.TotalTokens, usage.CachedTokens, usage.CacheCreationTokens)
}

// printRunUsage prints a [run-usage] line to stderr: the whole run's tokens,
// summed over every LLM call, where [usage] shows only the last call.
// Format: [run-usage] calls=N input=N output=N total=N cached=N
func printRunUsage(a *app.Agent) {
	usage, calls := a.LastRunUsage()
	if calls == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "[run-usage] calls=%d input=%d output=%d total=%d cached=%d\n",
		calls, usage.InputTokens, usage.OutputTokens, usage.TotalTokens, usage.CachedTokens)
}

// loadPluginsFromFlags loads plugins specified via --plugin-marketplace and
// --plugin flags. Errors are logged but never fatal — a broken plugin must
// not prevent klein from starting. Returns the successfully loaded plugins
// in the order: marketplace first, then individual --plugin arguments.
func loadPluginsFromFlags(marketplace string, pluginDirs []string, logger *pkgLogger.Logger) []*pluginpkg.Plugin {
	var out []*pluginpkg.Plugin

	if marketplace != "" {
		mp, err := pluginpkg.LoadMarketplace(marketplace)
		if err != nil {
			logger.Warn("Failed to load plugin marketplace", "path", marketplace, "error", err)
		} else {
			fmt.Printf("Loaded marketplace %q with %d plugin(s) from %s\n", mp.Name, len(mp.Plugins), marketplace)
			for _, p := range mp.Plugins {
				out = append(out, p)
			}
		}
	}

	for _, dir := range pluginDirs {
		p, err := pluginpkg.LoadPlugin(dir, "")
		if err != nil {
			logger.Warn("Failed to load plugin", "path", dir, "error", err)
			continue
		}
		out = append(out, p)
		fmt.Printf("Loaded plugin %q from %s\n", p.Name, dir)
	}

	return out
}

// terminalApprover prompts the user (y/N) for a backend's on-request approvals.
//
// gate is what the session's output goes through. The backend keeps working
// while it waits for an answer, and so do its subagents: without holding their
// output the question scrolls away and klein looks hung.
type terminalApprover struct {
	backend string
	gate    *console.Gate
	in      *console.Input
	out     io.Writer
}

func newTerminalApprover(backend string, gate *console.Gate) terminalApprover {
	return terminalApprover{backend: backend, gate: gate, in: console.Stdin(), out: os.Stdout}
}

// approvalPhrase turns the kind of request into the words the prompt uses. The
// client hands over a kind and stops there; every surface that asks a human
// phrases it for that human, and this is the terminal's phrasing.
func approvalPhrase(kind agentserver.ApprovalKind) string {
	switch kind {
	case agentserver.ApprovalFileChange:
		return "edit files"
	case agentserver.ApprovalMCPTool:
		return "use an MCP tool"
	default:
		return "run a command"
	}
}

// Approve blocks on the user, until the backend withdraws the request or the turn
// ends. Only an answer typed while the question is on screen counts.
func (t terminalApprover) Approve(ctx context.Context, req agentserver.ApprovalRequest) bool {
	asking, release, ok := t.gate.Hold(ctx)
	if !ok {
		return false // it was withdrawn while another prompt was up
	}
	defer release()
	keys, err := t.in.Lease(asking)
	if err != nil {
		return false
	}
	defer keys.Close()
	if !keys.Discard() {
		return false // Ctrl+C
	}

	fmt.Fprintf(t.out, "\n🔐 %s wants to %s:\n    %s\nApprove? [y/N] ",
		t.backend, approvalPhrase(req.Kind), req.Summary)
	line, err := bufio.NewReader(keys).ReadString('\n')
	if ctx.Err() != nil {
		fmt.Fprintln(t.out, "\n(no longer needed)")
	}
	if !release() || err != nil {
		return false // a line cut short is not an answer
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}

// proxiedMCPTools resolves appserver.proxy_mcp_servers into the live tool
// managers to offer a whole-agent backend as dynamic tools. Returns nil when
// there is no MCP integration or nothing was opted in, which is the common case.
//
// The managers are the ones klein is already using, not copies: a backend that
// calls one reaches the MCP server running on this machine, which for a dialed
// app-server is the only place its answers mean anything.
func proxiedMCPTools(integration *mcp.Integration, settings *config.Settings) []domain.ToolManager {
	if integration == nil || len(settings.AppServer.ProxyMCPServers) == 0 {
		return nil
	}
	proxied := integration.ProxyToolManager(settings.AppServer.ProxyMCPServers)
	if proxied == nil {
		return nil
	}
	return []domain.ToolManager{proxied}
}

// hasEnabledMCPServers checks if there are any enabled MCP servers
func hasEnabledMCPServers(servers []domain.MCPServerConfig) bool {
	for _, server := range servers {
		if server.Enabled {
			return true
		}
	}
	return false
}

// initializeMCP initializes MCP integration with enabled servers from settings
func initializeMCP(ctx context.Context, settings *config.Settings, logger *pkgLogger.Logger) *mcp.Integration {
	integration := mcp.NewIntegration()

	var connectedServers []string
	var failedServers []string

	// WithAuthDir, not MCP.Servers: an OAuth server needs the credential-store
	// path, which is derived from the base dir and so is not in its own table.
	for _, serverConfig := range settings.MCPServersWithAuthDir() {
		if !serverConfig.Enabled {
			continue
		}

		if err := integration.AddServer(ctx, serverConfig); err != nil {
			// A server that has simply never been logged in is not a
			// misconfiguration, and saying "failed to connect" sends the user to
			// the settings file instead of to the one command that fixes it.
			if errors.Is(err, mcp.ErrOAuthLoginRequired) {
				logger.Warn("MCP server needs an interactive login",
					"server", serverConfig.Name,
					"run", "klein mcp login "+serverConfig.Name)
			} else {
				logger.Warn("Failed to connect to MCP server",
					"server", serverConfig.Name, "error", err)
			}
			failedServers = append(failedServers, serverConfig.Name)
		} else {
			connectedServers = append(connectedServers, serverConfig.Name)
		}
	}

	if len(connectedServers) > 0 {
		logger.DebugWithIntention(pkgLogger.IntentionSuccess, "Successfully connected to MCP servers",
			"servers", connectedServers)
	}
	if len(failedServers) > 0 {
		logger.Warn("Failed to connect to MCP servers",
			"servers", failedServers)
	}

	if len(connectedServers) == 0 {
		logger.Warn("No MCP servers connected")
		return nil
	}

	return integration
}
