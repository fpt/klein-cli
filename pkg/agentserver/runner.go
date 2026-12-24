// Package agentserver is a client for the codex app-server protocol: it opens an
// agent — spawning a process, or dialing one already listening on a TCP address
// — starts threads on it, runs turns, and reports what happened along the way.
//
// Such a server is a whole agent, not a model — it runs its own reasoning and
// tool loop, and a turn is one request in and one answer out, with progress
// arriving as notifications in between. Two implementations are known to work:
// codex itself (`codex app-server`) and rs-gallium (`gallium app-server`), and
// anything implementing the same subset — initialize with `experimentalApi`,
// thread/start, turn/start, plus `dynamicTools` — should work too. That subset
// is treated as a contract: a server is driven through it alone unless the
// caller names a Dialect saying otherwise.
//
// The package depends on nothing outside the standard library and the codex SDK,
// which is deliberate and enforced by a test. Everything it needs from its caller
// arrives through the small interfaces in types.go — DynamicTools to offer tools
// the server may call back for, Observer to watch a turn, Approver to answer
// permission requests, Logger for protocol drift. All are optional; a nil one
// means the client does without.
//
// A caller wanting nothing but the answer needs three lines:
//
//	runner, err := agentserver.NewRunner(ctx, agentserver.Config{
//		Command: "gallium", Args: []string{"app-server"}, Cwd: dir,
//	})
//	threadID, text, err := runner.RunTurn(ctx, "", "what changed today?", "", nil)
//	defer runner.Close()
//
// It speaks the low-level JSON-RPC protocol rather than the SDK's Thread helpers
// for one reason: dynamic tools require the `experimentalApi` capability
// negotiated at initialize, which the SDK's New() does not send. The server then
// calls back for those tools over the same connection, whichever kind it is (see
// dynamictools.go).
//
// klein's own use of this package — the adapters from klein's tool managers,
// event stream, and settings — lives in internal/agentbackend. See doc/DESIGN.md.
package agentserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/pmenglund/codex-sdk-go/protocol"
	"github.com/pmenglund/codex-sdk-go/rpc"
)

// Config configures a Runner. Model/Effort come from klein's llm settings; the
// rest from the optional "codex"/"appserver" settings block.
type Config struct {
	Tools      DynamicTools
	MCPServers map[string]any
	// ThreadConfig is further server configuration for the threads this Runner
	// starts, keyed as in the server's own config file. MCPServers wins over an
	// mcp_servers key here.
	ThreadConfig map[string]any
	Approver     Approver // decides on-request approvals (nil = auto-accept, for headless)
	// Command and Args spawn the app-server ("codex app-server", "gallium app-server").
	Command string
	// Address dials an app-server already listening on "host:port" instead of
	// spawning one, so the agent can run on another machine while the dynamic
	// tools it calls back for still run here. Mutually exclusive with Command —
	// and with Args and Env, which describe how to launch a child: a server
	// reached this way is a process this client neither starts, nor configures,
	// nor stops.
	//
	// The connection is unauthenticated and unencrypted: whatever reaches that
	// port runs turns on that agent, with whatever tools the server lends it —
	// nothing, for a server that serves none of its own, and everything they can
	// do as the user it runs as for one that does. So the address belongs on
	// loopback, an SSH tunnel, or an overlay network that does the
	// authenticating. There is deliberately no default.
	Address string
	Args    []string
	// Env holds environment overrides for the child (an app-server is configured
	// purely by env; see appServerEnv). Empty means the child inherits klein's
	// environment.
	Env []string
	// Dialect names which app-server this is, for the little
	// implementation-specific behavior the client has (see Dialect).
	Dialect Dialect
	// Logger reports item types the backend sent that this renderer has no case
	// for. Optional: nil keeps the old silence, which is what the tests use.
	Logger         Logger
	Model          string
	Effort         string
	ApprovalPolicy string
	SandboxMode    string
	Cwd            string
	// SandboxAccess, if set, is asked at the start of every turn what that turn
	// may reach beyond the thread's own sandbox. It only ever adds to a
	// workspace-write sandbox: a read-only one stays read-only.
	SandboxAccess func() SandboxAccess
}

// SandboxAccess is access added to a workspace-write sandbox.
type SandboxAccess struct {
	WritableRoots []string // absolute paths
	Network       bool
}

// Runner wraps a single app-server — a process it spawned, or a connection to
// one already running — shared across all klein sessions. Each session maps to
// one thread on it (RunTurn's threadID). Turns are serialized (one server; and
// klein's tool stores assume a single writer).
type Runner struct {
	cfg    Config
	client *rpc.Client
	// link is the dialed connection when there is one, kept for the single
	// question stdio never has to ask: has this connection died? nil when the
	// app-server was spawned.
	link    *tcpTransport
	started map[string]bool
	// sandboxes holds, by thread, the sandbox the server gave it. Guarded by mu.
	sandboxes map[string]*threadSandbox
	dynTools  []map[string]any

	// Two locks, because they are held for very different spans.
	//
	// mu serializes whole turns. clientMu guards client, link, closed and active, and is
	// held only long enough to read or replace the handle — so Close does not
	// wait out the turn it is stopping, and a redial mid-turn cannot be read
	// half-done. clientMu is a leaf: never take mu while holding it.
	mu       sync.Mutex
	clientMu sync.Mutex
	// closed marks a Runner that has been shut down, so a turn still in flight
	// cannot redial its way back to a live server afterwards.
	closed bool
	// active is the turn RunTurn is running, if any, for SteerTurn to add to.
	// Guarded by clientMu rather than mu, which the turn holds throughout.
	active *activeTurn
	// startGraceOverride shortens startTurnGrace for tests; zero uses the const.
	startGraceOverride time.Duration
}

// conn returns the live client, or an error when there is none: the Runner was
// closed, or a redial failed and left it without one.
//
// The turn path goes through here rather than reading r.client, and takes the
// handle once — so a Close landing mid-turn ends the turn with an error from a
// closed connection, rather than a nil dereference on a field that changed
// underneath it.
func (r *Runner) conn() (*rpc.Client, error) {
	r.clientMu.Lock()
	defer r.clientMu.Unlock()
	if r.closed {
		return nil, errors.New("the app-server connection is closed")
	}
	if r.client == nil {
		return nil, errors.New("no app-server connection")
	}
	return r.client, nil
}

// setConn publishes a freshly opened connection, or refuses it because Close
// got there first — in which case the caller's new client is closed here rather
// than left running with nobody holding it.
func (r *Runner) setConn(client *rpc.Client, link *tcpTransport) error {
	r.clientMu.Lock()
	if r.closed {
		r.clientMu.Unlock()
		_ = client.Close()
		return errors.New("the app-server connection was closed while reconnecting")
	}
	r.client, r.link = client, link
	r.clientMu.Unlock()
	return nil
}

// dropConn closes the current connection and forgets it, so needsRedial sees a
// Runner with nothing to talk to. Closing happens outside the lock: it can
// block, and nothing else may proceed while clientMu is held.
func (r *Runner) dropConn() {
	r.clientMu.Lock()
	client := r.client
	r.client, r.link = nil, nil
	r.clientMu.Unlock()
	if client != nil {
		_ = client.Close()
	}
}

const clientName = "klein"

// NewRunner opens the app-server, negotiates the experimentalApi capability,
// and precomputes the dynamic-tool specs. Close it to let the server go. Either
// spawns cfg.Command (requiring the backend binary on PATH, or an explicit path
// in settings) or dials cfg.Address; auth/model are the backend's own.
func NewRunner(ctx context.Context, cfg Config) (*Runner, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}

	runner := &Runner{
		cfg:       cfg,
		dynTools:  buildDynamicTools(cfg.Tools, cfg.Dialect),
		started:   make(map[string]bool),
		sandboxes: make(map[string]*threadSandbox),
	}
	if err := runner.connect(ctx); err != nil {
		return nil, err
	}
	return runner, nil
}

// validate rejects a configuration that cannot mean anything, before a dial or a
// spawn turns it into an error that looks like the server's fault.
func (c Config) validate() error {
	switch {
	case c.Command == "" && c.Address == "":
		return errors.New("agent backend: no command configured")
	case c.Command != "" && c.Address != "":
		return fmt.Errorf(
			"agent backend: both a command (%s) and an address (%s) are configured; "+
				"an app-server is either spawned or dialed, not both", c.Command, c.Address)
	}
	if c.Address == "" {
		return nil
	}
	// Args and Env describe how to launch a child process, and a dialed server is
	// not one: it was started and configured wherever it runs. Dropping them
	// silently would leave a user believing they had chosen a model, or a
	// subcommand, that never reached anything.
	var stray []string
	if len(c.Args) > 0 {
		stray = append(stray, "arguments ("+strings.Join(c.Args, " ")+")")
	}
	if len(c.Env) > 0 {
		stray = append(stray, "environment overrides ("+strings.Join(envKeys(c.Env), ", ")+")")
	}
	if len(stray) > 0 {
		return fmt.Errorf(
			"agent backend: %s cannot reach the app-server at %s, which is a separate process, "+
				"started and configured on its own machine; set them where that server runs, "+
				"or remove them",
			strings.Join(stray, " and "), c.Address)
	}
	return nil
}

// target names the app-server for error messages: an address when dialed, the
// binary when spawned.
func (c Config) target() string {
	if c.Address != "" {
		return c.Address
	}
	return c.Command
}

// connect opens a transport to the app-server and negotiates a session on it.
// Called once by NewRunner, and again by ensureConnected when a dialed
// connection has died.
func (r *Runner) connect(ctx context.Context) error {
	transport, link, err := r.openTransport(ctx)
	if err != nil {
		return err
	}

	handler := deferringHandler{&toolHandler{tools: r.cfg.Tools, approver: r.cfg.Approver, logger: r.cfg.Logger}}
	client := rpc.NewClient(transport, rpc.ClientOptions{RequestHandler: handler})

	if _, err := client.Initialize(ctx, protocol.InitializeParams{
		ClientInfo:   protocol.ClientInfo{Name: clientName, Version: "1.0"},
		Capabilities: &protocol.InitializeCapabilities{ExperimentalApi: true},
	}); err != nil {
		_ = client.Close()
		return fmt.Errorf("initialize %s app-server: %w", r.cfg.target(), err)
	}
	if err := client.Notify(ctx, "initialized", nil); err != nil {
		_ = client.Close()
		return fmt.Errorf("%s initialized notify: %w", r.cfg.target(), err)
	}

	// Eagerly validate codex is logged in so an auth failure surfaces at klein
	// startup, not on the user's first prompt. Skipped for the generic backend —
	// see probeReady.
	if err := probeReady(ctx, client, r.cfg.Dialect); err != nil {
		_ = client.Close()
		return err
	}

	if err := r.setConn(client, link); err != nil {
		return err
	}
	// Thread ids belong to the connection that issued them. A server hands out
	// per-connection, sequential ids, so after a redial "thread_1" names a
	// thread this client never started — and turn/start on it is refused.
	// Forgetting them here is what makes the next turn open a fresh thread.
	clear(r.started)
	return nil
}

// openTransport spawns or dials, per the config. The second result is the same
// transport when it is a dialed one, which is the only kind that can be
// reconnected; nil for stdio, where a dead child is simply dead.
func (r *Runner) openTransport(ctx context.Context) (rpc.Transport, *tcpTransport, error) {
	if r.cfg.Address != "" {
		// ctx bounds the dial only — net.Dialer stops consulting it once
		// connected, so the connection is not tied to the caller's context.
		link, err := dialTCP(ctx, r.cfg.Address)
		if err != nil {
			return nil, nil, err
		}
		return link, link, nil
	}

	// The spawn context governs process startup only; lifetime is tied to Close.
	// klein's own transport (not rpc.SpawnStdio) so the child's env can carry the
	// backend's config-derived settings.
	transport, err := spawnStdio(
		context.WithoutCancel(ctx), r.cfg.Command, r.cfg.Args, childEnv(r.cfg.Env), os.Stderr,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("spawn %s app-server: %w", r.cfg.Command, err)
	}
	return transport, nil, nil
}

// ensureConnected redials an app-server whose connection has died, so a turn the
// user just asked for is not refused by a link that broke while klein sat idle —
// a laptop that slept, a server that restarted, another client that took the
// session.
//
// Only ever from a turn, never on a timer. A server that serves one client at a
// time gives the session to whoever connected last, so a background reconnect
// would let two idle klein instances take it from each other forever; tied to a
// turn, reclaiming a session takes someone actually typing.
//
// The conversation does not survive this. connect() forgets its thread ids, so
// the next turn opens a fresh thread — and a thread's history lives on the
// server, not here: this client sends a prompt per turn and nothing else. The
// new thread therefore begins with the developerInstructions the caller passes
// and no memory of anything said before it.
//
// Re-seeding is the caller's to do, and RunTurn's contract is what makes it
// possible. developerInstructions is read at every thread start, so a caller
// that puts the conversation so far in there hands it to whichever thread ends
// up carrying the turn; and a threadID coming back different from the one
// passed in is how the caller learns this happened. What no re-seed brings back
// is the backend's own working state — files it had read, commands it had run.
func (r *Runner) ensureConnected(ctx context.Context) error {
	if !r.needsRedial() {
		return nil
	}
	if r.cfg.Logger != nil {
		r.cfg.Logger.Warn(
			"the app-server connection was lost; reconnecting, and this turn starts a new thread",
			"address", r.cfg.Address,
		)
	}

	r.dropConn()

	if err := r.connect(ctx); err != nil {
		// The runner keeps no client, so the next turn tries again rather than
		// calling through a nil one: a server that is down now (rebooting, a
		// tunnel not yet up) is usually back before the user has stopped typing.
		return fmt.Errorf("reconnecting to the app-server at %s: %w", r.cfg.Address, err)
	}
	return nil
}

// needsRedial reports whether the next turn has to open a connection first: one
// that hung up, or one a previous reconnect failed to replace. Never true for a
// spawned server — there is no redialing a dead child process, and pretending
// otherwise would turn a clear failure into a nil client dereference.
func (r *Runner) needsRedial() bool {
	if r.cfg.Address == "" {
		return false
	}
	r.clientMu.Lock()
	defer r.clientMu.Unlock()
	// A closed Runner has nothing to redial to. Answering "no" here is not a
	// claim that the connection is fine — it sends the turn on to fail at conn()
	// with the reason, instead of dialing a server it is about to refuse.
	if r.closed {
		return false
	}
	return r.client == nil || (r.link != nil && r.link.hungUp())
}

// probeReady checks that a codex app-server is authenticated. initialize
// succeeds even when codex is logged out, so without this the first failure only
// appears on the first turn.
//
// It is codex-only by design. `account/read` is NOT part of the protocol subset
// klein requires of a generic app-server (initialize, thread/start, turn/start,
// dynamicTools), so probing one would reject conforming implementations that
// have no account concept at all. Nothing is lost by skipping it: there is no
// login to validate, and `initialize` is itself a round trip, so a dead or
// non-conforming server has already failed by this point.
func probeReady(ctx context.Context, client *rpc.Client, dialect Dialect) error {
	if dialect != DialectCodex {
		return nil
	}

	var resp protocol.GetAccountResponse
	if err := client.Call(ctx, "account/read", protocol.GetAccountParams{}, &resp); err != nil {
		return fmt.Errorf("codex readiness check (account/read) failed: %w", err)
	}
	// Account is a union value rather than a pointer, so "no account" is an
	// omitted field: its raw payload is empty.
	if resp.RequiresOpenaiAuth && len(resp.Account.RawJSON()) == 0 {
		return errors.New("codex is not logged in — run `codex login` (or configure an API key for the codex CLI)")
	}
	return nil
}

// RunTurn runs one turn against a codex thread and returns the thread id and the
// final assistant text. An empty threadID (or one this process neither started
// nor forked) begins a fresh thread with klein's dynamic tools registered. To
// continue a thread from an earlier process, fork it first (ForkThread) and
// pass the id that returns.
//
// developerInstructions steers the new thread, and is read only when one is
// started. It is where a caller puts anything a fresh thread must begin with,
// including the conversation so far: the server holds a thread's history, so a
// thread started here has none.
//
// A returned id that differs from the one passed in means the thread was
// replaced rather than continued — this process did not start the old one, or
// the connection behind it died (see ensureConnected). For a caller that keeps
// its own log of the exchange, that is the signal to re-seed.
func (r *Runner) RunTurn(
	ctx context.Context, threadID, prompt, developerInstructions string, obs Observer,
) (string, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if obs == nil {
		obs = discardObserver{}
	}

	if err := r.ensureConnected(ctx); err != nil {
		return threadID, "", err
	}

	if threadID == "" || !r.started[threadID] {
		id, err := r.startThread(ctx, developerInstructions)
		if err != nil {
			return threadID, "", err
		}
		r.started[id] = true
		threadID = id
	}

	resp, err := r.runTurn(ctx, threadID, prompt, obs)
	if err != nil {
		return threadID, "", err
	}
	return threadID, resp, nil
}

// ForkThread forks the thread sourceThreadID (thread/fork) and returns the new
// thread's id, which RunTurn then continues: the fork begins with the source's
// history, read from the rollout the server persisted, so the source may be a
// thread another process ran — an earlier run of the same job. The source is
// left as it was, and forking it again gives a second, independent continuation.
//
// developerInstructions replaces the source's when not empty. The Runner's
// model, sandbox, approval policy and MCP servers apply to the fork as they do
// to a thread it starts. Its dynamic tools do not: thread/fork takes none, and
// the fork keeps the ones the source was started with (codex persists them with
// the thread). Calls to them still arrive here, so the Runner's Tools must
// answer the same names.
//
// By default the fork carries the source's whole history. ForkThrough or
// ForkBefore cuts it at a turn instead — to retry from before a turn that went
// wrong, or to branch a job off a known-good point. Turn ids come from a
// TurnObserver.
//
// An error means there is nothing to continue — the source is unknown to this
// server (its rollout is gone, or CODEX_HOME is another one), the turn named is
// not one of its turns, or the backend has no thread/fork. The caller starts a
// fresh thread instead: RunTurn with "".
func (r *Runner) ForkThread(
	ctx context.Context, sourceThreadID, developerInstructions string, opts ...ForkOption,
) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if sourceThreadID == "" {
		return "", errors.New("codex thread/fork: no thread to fork")
	}
	var at forkPoint
	for _, opt := range opts {
		opt(&at)
	}
	if err := at.validate(); err != nil {
		return "", err
	}
	if err := r.ensureConnected(ctx); err != nil {
		return "", err
	}

	params := r.threadParams(developerInstructions)
	params[keyThreadID] = sourceThreadID
	// The history is the server's to keep; returning it would only be read past.
	params["excludeTurns"] = true
	if at.through != nil {
		params["lastTurnId"] = *at.through
	}
	if at.before != nil {
		params["beforeTurnId"] = *at.before
	}

	var resp struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Sandbox map[string]any `json:"sandbox"`
	}
	client, err := r.conn()
	if err != nil {
		return "", err
	}
	if err := client.Call(ctx, "thread/fork", params, &resp); err != nil {
		return "", fmt.Errorf("codex thread/fork %s: %w", sourceThreadID, err)
	}
	if resp.Thread.ID == "" {
		return "", errors.New("codex thread/fork returned no thread id")
	}
	r.started[resp.Thread.ID] = true
	r.sandboxes[resp.Thread.ID] = &threadSandbox{base: resp.Sandbox}
	return resp.Thread.ID, nil
}

// ArchiveThread archives threadID (thread/archive). codex keeps its history but
// lists it no more, and thread/unarchive brings it back. Threads it spawned
// (subagents) are archived with it. Archiving one already archived is an error
// (codex 0.164: "no rollout found"), as is one the backend does not know.
//
// It is for threads the caller is done with — a session's thread replaced by a
// fresh one, the source of a fork that has taken over. An archived thread
// cannot be forked until it is unarchived, so the source of a fork is done
// with only once nothing will fork it again. The thread may be one an earlier
// process ran. This Runner forgets it either way, so a later RunTurn naming it
// starts a new thread rather than continuing one the backend has put away.
//
// It waits for a turn the Runner is running to end first. codex would otherwise
// shut the thread down mid-turn.
func (r *Runner) ArchiveThread(ctx context.Context, threadID string) error {
	return r.removeThread(ctx, "thread/archive", threadID)
}

// DeleteThread deletes threadID (thread/delete) and its history for good,
// along with any threads it spawned. Unlike ArchiveThread there is no undo, and
// a thread the backend does not know — one already deleted — is an error.
//
// A thread that has been forked cannot be deleted while a fork of it exists: a
// fork's history refers to its source's rather than copying it, and codex
// refuses (0.164: "forked history still references it"). Delete the forks
// first, or archive the source instead.
//
// Otherwise it behaves as ArchiveThread does: it waits out a running turn, and
// the Runner forgets the thread — also when the delete was refused and the
// thread is still there. To go on with such a thread, fork it (ForkThread);
// RunTurn naming it would start a new one.
func (r *Runner) DeleteThread(ctx context.Context, threadID string) error {
	return r.removeThread(ctx, "thread/delete", threadID)
}

func (r *Runner) removeThread(ctx context.Context, method, threadID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if threadID == "" {
		return fmt.Errorf("codex %s: no thread named", method)
	}
	// Forgotten even if the call fails. The caller is done with the thread, and
	// a failure can come after codex has already shut it down — continuing it
	// then would fail on the next turn instead of starting a new one. The cost
	// is a refusal that left the thread untouched (a delete of a forked
	// thread): it is forgotten too, and only ForkThread reaches it again.
	defer delete(r.started, threadID)
	defer delete(r.sandboxes, threadID)

	if err := r.ensureConnected(ctx); err != nil {
		return err
	}
	client, err := r.conn()
	if err != nil {
		return err
	}
	var resp struct{}
	if err := client.Call(ctx, method, map[string]any{keyThreadID: threadID}, &resp); err != nil {
		return fmt.Errorf("codex %s %s: %w", method, threadID, err)
	}
	return nil
}

// ErrNoActiveTurn is SteerTurn's answer when no turn is running on the thread
// to add the input to. The caller sends it as the next turn instead.
var ErrNoActiveTurn = errors.New("no turn is running on that thread")

// SteerTurn adds prompt to the turn RunTurn is running on threadID
// (turn/steer), for input that arrives while the backend is still working — a
// message sent mid-turn, a correction typed during a long run. The model reads
// it within that turn, so the text RunTurn returns is its answer to both.
//
// Unlike every other Runner method, it runs alongside a turn rather than after
// it: that is its whole purpose. It goes over the connection the turn is
// listening on, and names the turn it expects (expectedTurnId), so it can only
// ever reach the turn the caller saw running.
//
// ErrNoActiveTurn means nothing is running on threadID here. Any other error
// usually means the input was not delivered — most often the turn ended first
// ("no active turn to steer"), or the backend has no turn/steer — and the
// caller should send it as the next turn. The one exception is a connection
// that failed after sending, which cannot say whether the backend got it.
func (r *Runner) SteerTurn(ctx context.Context, threadID, prompt string) error {
	if prompt == "" {
		return errors.New("codex turn/steer: no input")
	}
	r.clientMu.Lock()
	at := r.active
	r.clientMu.Unlock()
	if at == nil || at.threadID != threadID {
		return ErrNoActiveTurn
	}

	params := map[string]any{
		keyThreadID:      threadID,
		"input":          textInput(prompt),
		"expectedTurnId": at.turnID,
	}
	var resp struct {
		TurnID string `json:"turnId"`
	}
	if err := at.client.Call(ctx, "turn/steer", params, &resp); err != nil {
		return fmt.Errorf("codex turn/steer %s: %w", at.turnID, err)
	}
	return nil
}

// activeTurn is a running turn and the connection it listens on.
type activeTurn struct {
	client           *rpc.Client
	threadID, turnID string
}

func (r *Runner) setActive(at *activeTurn) {
	r.clientMu.Lock()
	r.active = at
	r.clientMu.Unlock()
}

// textInput is a user message of plain text, as turn/start and turn/steer take it.
func textInput(text string) []map[string]any {
	return []map[string]any{{keyType: keyText, keyText: text}}
}

// ForkOption chooses where in the source's history ForkThread cuts.
type ForkOption func(*forkPoint)

// ForkThrough ends the fork's history with turnID, inclusive: later turns are
// left out. The turn must have finished.
func ForkThrough(turnID string) ForkOption {
	return func(p *forkPoint) { p.through = &turnID }
}

// ForkBefore ends the fork's history just before turnID, leaving out that turn
// and every later one — the fork is the thread as it stood before turnID ran.
func ForkBefore(turnID string) ForkOption {
	return func(p *forkPoint) { p.before = &turnID }
}

// forkPoint holds pointers so that an option given an empty id is told apart
// from no option: an empty id is a caller that lost the turn it meant, and
// forking the whole history in its place would hide that.
type forkPoint struct {
	through, before *string
}

func (p forkPoint) validate() error {
	if p.through != nil && p.before != nil {
		return errors.New("codex thread/fork: ForkThrough and ForkBefore cannot be combined")
	}
	if (p.through != nil && *p.through == "") || (p.before != nil && *p.before == "") {
		return errors.New("codex thread/fork: no turn to fork at")
	}
	return nil
}

// threadParams is what thread/start and thread/fork share: where the thread
// runs and under which policy, model, instructions and MCP servers.
func (r *Runner) threadParams(developerInstructions string) map[string]any {
	params := map[string]any{
		"cwd":            r.cfg.Cwd,
		"approvalPolicy": r.approvalPolicy(),
		"sandbox":        r.sandboxMode(),
	}
	if r.cfg.Model != "" {
		params["model"] = r.cfg.Model
	}
	if developerInstructions != "" {
		params["developerInstructions"] = developerInstructions
	}
	threadConfig := make(map[string]any, len(r.cfg.ThreadConfig)+1)
	maps.Copy(threadConfig, r.cfg.ThreadConfig)
	if len(r.cfg.MCPServers) > 0 {
		threadConfig["mcp_servers"] = r.cfg.MCPServers
	}
	if len(threadConfig) > 0 {
		params["config"] = threadConfig
	}
	return params
}

func (r *Runner) startThread(ctx context.Context, developerInstructions string) (string, error) {
	params := r.threadParams(developerInstructions)
	if len(r.dynTools) > 0 {
		params["dynamicTools"] = r.dynTools
	}

	// codex's ThreadStartResponse carries the id inside the thread object.
	var resp struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Sandbox map[string]any `json:"sandbox"`
	}
	client, err := r.conn()
	if err != nil {
		return "", err
	}
	if err := client.Call(ctx, "thread/start", params, &resp); err != nil {
		return "", fmt.Errorf("codex thread/start: %w", err)
	}
	if resp.Thread.ID == "" {
		return "", errors.New("codex thread/start returned no thread id")
	}
	r.sandboxes[resp.Thread.ID] = &threadSandbox{base: resp.Sandbox}
	return resp.Thread.ID, nil
}

// runTurn starts a turn and drains notifications until the turn completes,
// returning the last agent message text. Intermediate items (commands run,
// reasoning, file changes, tool calls) are reported to obs as they stream in so
// the caller can show what the backend is doing, not just the final text.
func (r *Runner) runTurn(
	ctx context.Context, threadID, prompt string, obs Observer,
) (string, error) {
	// Taken once and used for the whole turn, including the goroutine below:
	// two reads could straddle a redial and leave the turn talking to one
	// connection and listening to another.
	client, err := r.conn()
	if err != nil {
		return "", err
	}
	iter := client.SubscribeNotifications(0)
	defer iter.Close()

	turnParams := map[string]any{
		keyThreadID: threadID,
		"input":     textInput(prompt),
	}
	if r.cfg.Effort != "" {
		turnParams["effort"] = r.cfg.Effort
	}
	sandbox := r.sandboxes[threadID]
	policy, widened := r.turnSandbox(sandbox)
	if policy != nil {
		turnParams["sandboxPolicy"] = policy
		// A start that fails may still have been applied, so until one succeeds
		// the thread counts as widened and the next turn states its sandbox.
		sandbox.widened = true
	}
	turnID, err := r.startTurn(ctx, client, threadID, turnParams)
	if err == nil && policy != nil {
		sandbox.widened = widened
	}
	if err != nil {
		// A start that was canceled in flight may still have left a turn running,
		// and startTurn hands back its id when it managed to learn one. An empty
		// id (a refusal, a dead transport) makes this a no-op.
		r.interruptTurn(ctx, threadID, turnID)
		return "", fmt.Errorf("codex turn/start: %w", err)
	}
	// Registered before the observer hears of the turn, so one that steers in
	// response — from the callback itself or from a goroutine it wakes — finds
	// the turn there to steer.
	r.setActive(&activeTurn{client: client, threadID: threadID, turnID: turnID})
	defer r.setActive(nil)
	if o, ok := obs.(TurnObserver); ok && turnID != "" {
		o.TurnStarted(threadID, turnID)
	}

	progress := &turnProgress{
		obs:       obs,
		announced: map[string]bool{},
		logger:    r.cfg.Logger,
		reported:  map[string]bool{},
	}
	final := ""
	for {
		note, err := iter.Next(ctx)
		if err != nil {
			// Ctrl+C (or any canceled/expired context) lands here. Leaving now
			// would abandon a turn the backend is still running: it holds the
			// thread's turn slot, and the next turn/start is refused ("one turn
			// at a time") until it ends on its own.
			r.interruptTurn(ctx, threadID, turnID)
			return "", fmt.Errorf("codex notification stream: %w", err)
		}
		// The subscription is connection-wide, so notifications for other
		// threads arrive here too. Filtering once, before anything dispatches on
		// them, is what keeps another session's activity out of this turn — its
		// text, its verdict, and its token accounting alike.
		if id := noteThreadID(note.Raw); id != "" && id != threadID {
			continue
		}
		// Accounting is handled here rather than in classifyNote: it reports a
		// number and never changes what the turn does next, so it has no verdict
		// for a function whose only job is producing one.
		if note.Method == methodTokenUsage {
			progress.reportTokenUsage(note.Raw)
			continue
		}
		text, status := classifyNote(note, progress)
		if text != "" {
			final = text
		}
		switch status {
		case noteDone:
			return final, nil
		case noteFailed:
			return final, fmt.Errorf("codex turn failed: %s", string(note.Raw))
		default: // noteContinue
		}
	}
}

// startTurnGrace bounds how long a canceled turn/start is given to come back
// with its turn id. Short: the response is an acknowledgement the backend sends
// before doing any of the turn's work, so if it has not arrived by now it is not
// going to arrive in time to be useful.
const startTurnGrace = 3 * time.Second

// startTurn issues turn/start and returns the new turn's id — the handle
// turn/interrupt needs.
//
// The call deliberately does not travel on ctx. A request already on the wire
// has a turn behind it whether or not klein is still listening, and dropping the
// response loses the only handle for stopping it: the same abandoned-turn leak
// this path exists to prevent, in the window where the id does not exist yet. So
// a cancellation waits a bounded grace period for the id and returns it
// alongside the error, leaving the caller to interrupt.
//
// A response that arrives after that grace is not discarded either: by then
// nobody is left to act on it, so the goroutine stops the turn itself. Ownership
// of that duty passes under the lock, so exactly one of the two does it.
func (r *Runner) startTurn(
	ctx context.Context, client *rpc.Client, threadID string, params map[string]any,
) (string, error) {
	// Already given up before asking: starting a turn would be work for nobody.
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("turn not started: %w", err)
	}

	type startResult struct {
		err error
		id  string
	}
	done := make(chan startResult, 1)
	var (
		mu        sync.Mutex
		abandoned bool // the caller stopped waiting; the goroutine cleans up
	)

	go func() {
		// codex answers turn/start at once and reports the rest by notification,
		// so this response is an acknowledgement, not the turn's outcome. Like
		// thread/start, the id travels inside the object (TurnStartResponse).
		var started struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		err := client.Call(context.WithoutCancel(ctx), "turn/start", params, &started)
		id := started.Turn.ID

		mu.Lock()
		if !abandoned {
			done <- startResult{id: id, err: err} // buffered: never blocks
			mu.Unlock()
			return
		}
		mu.Unlock()

		// Late. runTurn returned long ago and cannot interrupt what it never
		// learned the name of, so this is the only chance the turn gets to be
		// stopped rather than run on holding the thread's slot.
		r.interruptTurn(ctx, threadID, id)
	}()

	select {
	case res := <-done:
		return res.id, res.err
	case <-ctx.Done():
	}

	select {
	case res := <-done:
		// The turn exists and klein knows its id; the caller can now stop it.
		return res.id, fmt.Errorf("canceled while starting the turn: %w", ctx.Err())
	case <-time.After(r.startGrace()):
		mu.Lock()
		abandoned = true
		mu.Unlock()
		// The answer may have landed between the timer firing and the handover.
		select {
		case res := <-done:
			return res.id, fmt.Errorf("canceled while starting the turn: %w", ctx.Err())
		default:
		}
		return "", fmt.Errorf(
			"canceled while starting the turn, and it did not answer within %s: %w", r.startGrace(), ctx.Err())
	}
}

// startGrace is startTurnGrace, or the override tests set to keep themselves
// fast — nothing configures it at runtime.
func (r *Runner) startGrace() time.Duration {
	if r.startGraceOverride > 0 {
		return r.startGraceOverride
	}
	return startTurnGrace
}

// interruptTimeout bounds the wait for the backend to confirm the turn stopped.
// A backend with no interruption point (one blocked in a model call that ignores
// cancellation) would otherwise hold klein here indefinitely, and the caller has
// already given up on this turn.
const interruptTimeout = 10 * time.Second

// interruptTurn asks the backend to stop a turn klein is walking away from, and
// waits for it to confirm.
//
// The wait is the point, not politeness: the protocol parks the request and
// answers only once the turn has aborted, so a response means *stopped*, not
// *heard*. Returning before that would hand the next turn/start a thread whose
// slot is still taken.
//
// Best-effort. An app-server that predates turn/interrupt answers
// method-not-found, and there is nothing to do about it here — the caller is
// already returning an error, and the turn will free the thread when it ends on
// its own. It is worth a log line: it means Ctrl+C left work running.
func (r *Runner) interruptTurn(ctx context.Context, threadID, turnID string) {
	if turnID == "" {
		return
	}
	// ctx is the reason we are here — canceled or expired — so the interrupt
	// cannot travel on it, or it would fail before reaching the backend.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), interruptTimeout)
	defer cancel()

	client, err := r.conn()
	if err != nil {
		// Nothing to interrupt through: the connection this turn ran on is gone,
		// which already ended it.
		return
	}
	params := map[string]any{keyThreadID: threadID, keyTurnID: turnID}
	if err := client.Call(ctx, "turn/interrupt", params, &json.RawMessage{}); err != nil && r.cfg.Logger != nil {
		r.cfg.Logger.Warn(
			"could not stop the abandoned turn; the backend may still be working",
			"thread", threadID,
			"turn", turnID,
			"error", err,
		)
	}
}

// methodError is codex's `error` server notification (v2 ErrorNotification).
const methodError = "error"

// methodTokenUsage is codex's per-model-call accounting notification.
const methodTokenUsage = "thread/tokenUsage/updated"

type noteStatus int

const (
	noteContinue noteStatus = iota
	noteDone
	noteFailed
)

// noteThreadID reads the thread a notification names, or "" when it names none.
//
// Separate from classifyNote's own parse because the answer is needed before
// dispatch: the subscription is connection-wide, and every kind of notification
// — not only the ones that carry a verdict — has to be checked against the turn
// being run.
func noteThreadID(raw json.RawMessage) string {
	var p struct {
		ThreadID string `json:"threadId"`
	}
	_ = json.Unmarshal(raw, &p)
	return p.ThreadID
}

// classifyNote returns any assistant text carried by the notification and
// whether the turn is done/failed. It is only ever handed notifications for its
// own thread; the caller filters (see noteThreadID). Along the way it forwards
// item activity (item/started announces a command/tool call; item/completed
// carries its result or a completed reasoning block) to the progress tracker for
// display.
func classifyNote(note rpc.Notification, progress *turnProgress) (string, noteStatus) {
	var p struct {
		Item json.RawMessage `json:"item"`
		Turn struct {
			Status string `json:"status"`
		} `json:"turn"`
		// The `error` notification's payload (codex v2 ErrorNotification).
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		WillRetry bool `json:"willRetry"`
	}
	_ = json.Unmarshal(note.Raw, &p)
	switch note.Method {
	case "item/started":
		progress.render(p.Item, false)
	case "item/completed":
		progress.render(p.Item, true)
		if text, ok := extractText(p.Item); ok {
			return text, noteContinue
		}
	case "turn/completed":
		// codex spells every ending this way and puts the outcome in the
		// status, so the method alone does not say whether the turn worked.
		// Reading only the method reported a failed turn as a successful one
		// carrying whatever text happened to precede it.
		//
		// "interrupted" stays a success: the turn ended the way it was asked
		// to, and `final` holds what it had produced, which is what a user who
		// pressed Ctrl+C wants back.
		if p.Turn.Status == statusFailed {
			return "", noteFailed
		}
		return "", noteDone
	case methodError:
		// codex *does* define `error` as a server notification
		// (app-server-protocol v2 ErrorNotification: error, willRetry, threadId,
		// turnId), and willRetry is the whole point of reading it: codex sets it
		// on a stream error it is retrying itself, which by definition does not
		// interrupt the turn. Failing here would show the user a failure that
		// did not happen and abandon a turn still holding the thread's slot, so
		// the next turn/start collides with it ("one turn at a time"). The turn's
		// real outcome still arrives as turn/completed.
		if p.WillRetry {
			progress.reportRetry(p.Error.Message)
			return "", noteContinue
		}
		return "", noteFailed
	default:
		// Everything else is ignored, but not silently: an unhandled method is
		// how a client and a backend drift apart. There is deliberately no arm
		// for `turn/failed` — rs-gallium's own spelling, which gallium stopped
		// sending once it reported failures the codex way (fpt/rs-gallium#77/
		// #80) — so a backend old enough to still send it lands here and says
		// so, rather than hanging the turn in silence.
		progress.reportUnhandledMethod(note)
	}
	return "", noteContinue
}

// codexItem is the subset of a codex ThreadItem (see the app-server protocol's
// ItemCompletedNotification schema) that klein renders as progress. The `type`
// field discriminates the variant; the rest are variant-specific and left zero
// when absent.
//
// Fields whose shape differs between backends are kept raw and read through
// flexText. One field of the wrong Go type fails the whole item's decode, and an
// item that does not decode is not rendered at all — so a strict `string` here
// once hid every fileChange and every failed MCP call codex reported.
type codexItem struct {
	AggregatedOutput *string  `json:"aggregatedOutput"`
	ExitCode         *int     `json:"exitCode"`
	ID               string   `json:"id"`
	Type             string   `json:"type"`
	Command          string   `json:"command"`
	Status           string   `json:"status"`
	Tool             string   `json:"tool"`
	Server           string   `json:"server"`
	Query            string   `json:"query"`
	Summary          []string `json:"summary"`
	// Namespace qualifies a dynamicToolCall's tool, the way Server does an MCP
	// one. Null or absent for a tool registered without one.
	Namespace *string `json:"namespace"`
	// Success is the dynamicToolCall's own verdict, which codex reports apart
	// from status: a call can complete and still have failed.
	Success *bool `json:"success"`
	// Error is a string on some backends and codex's McpToolCallError
	// ({message}) on others.
	Error   json.RawMessage `json:"error"`
	Changes []struct {
		Path string `json:"path"`
		// Kind is codex's PatchChangeKind ({type: add|delete|update}), or a bare
		// string from a backend that flattens it.
		Kind json.RawMessage `json:"kind"`
	} `json:"changes"`
	// Tool-call input/output. Field names vary across backends and item variants,
	// so several output candidates are captured and the first non-empty is shown;
	// all are optional and absence degrades to the status string.
	Arguments json.RawMessage `json:"arguments"`
	Result    json.RawMessage `json:"result"`
	Output    json.RawMessage `json:"output"`
	Content   json.RawMessage `json:"content"`
	// codex's dynamicToolCall spells its output this way, and defines no
	// `result` field on that variant at all — so this is the only candidate
	// that carries anything for the tool calls gallium reports.
	ContentItems json.RawMessage `json:"contentItems"`
}

// flexText reads a field that is either a JSON string or an object naming its
// value under key, returning "" for null, absence, or any other shape.
func flexText(raw json.RawMessage, key string) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	if json.Unmarshal(obj[key], &s) == nil {
		return strings.TrimSpace(s)
	}
	return ""
}

// Synthetic tool names klein assigns to codex activity so it renders through
// the same ReAct event path as native tool use.
const (
	toolExec       = "exec"
	toolApplyPatch = "apply_patch"
	toolWebSearch  = "web_search"
)

// statusFailed is the codex CommandExecutionStatus/PatchApplyStatus value
// marking a command or patch that did not succeed.
const statusFailed = "failed"

// Argument keys used when announcing codex activity as tool calls.
const (
	argCommand = "command"
	argFiles   = "files"
	argQuery   = "query"
)

// turnProgress translates a turn's codex ThreadItems into ReAct-style events so
// the app layer renders backend activity through the same path as native tool
// use. It tracks which items have already been announced (by item id) so a
// tool call is shown exactly once whether codex emits item/started, only
// item/completed, or both.
type turnProgress struct {
	obs       Observer
	announced map[string]bool
	// logger reports item types nothing renders. Optional; nil stays silent.
	logger Logger
	// reported dedupes those reports by type, so a backend that sends an
	// unhandled variant on every item costs one line per turn, not one per item.
	reported map[string]bool
	// reportedMethods does the same for notification methods (see
	// reportUnhandledMethod). Separate from reported: the two namespaces are
	// unrelated, and one map would let an item type mask a method or vice versa.
	reportedMethods map[string]bool
}

// itemTypesKnownUnrendered are variants this renderer recognises and
// deliberately skips: the turn's own text arrives through extractText, and the
// rest are backend bookkeeping klein has no display for.
//
// Anything outside both this set and render's switch is reported, because a
// type nobody handles usually means the backend and the client have drifted
// apart — fpt/rs-gallium#49 was exactly that, and stayed invisible because an
// unrecognised type is indistinguishable from one deliberately ignored.
//
// The list is best-effort. If a legitimate variant turns up in the log, adding
// it here is the fix; the per-type dedupe keeps the cost to one line meanwhile.
//
// autoApprovalReview and permissions are here for that reason: the codex SDK
// carries item-scoped notifications for both (item/autoApprovalReview/{started,
// completed}, item/permissions/requestApproval), so they are ordinary codex
// bookkeeping rather than drift — klein handles approval through toolHandler and
// has nothing to display for the items themselves.
//
// userMessage is codex echoing back the prompt klein just sent, as the first
// item of every turn (both item/started and item/completed; verified against
// codex-cli 0.144.1). Displaying the user's own input back to them is noise, and
// leaving it out of this set made the drift warning fire on every single prompt.
//
// The tail of the list is the rest of codex's ThreadItem union as of codex-cli
// 0.164.0: legitimate variants klein has no display for, which would otherwise
// raise the drift warning against a perfectly current codex. functionCallOutput
// in particular carries the output of a call whose own item klein already
// renders, so showing it too would print the result twice.
var itemTypesKnownUnrendered = map[string]bool{
	"agentMessage":        true,
	"userMessage":         true,
	"plan":                true,
	"sleep":               true,
	"reviewMode":          true,
	"enteredReviewMode":   true,
	"exitedReviewMode":    true,
	"autoApprovalReview":  true,
	"permissions":         true,
	"functionCallOutput":  true,
	"contextCompaction":   true,
	"hookPrompt":          true,
	"imageView":           true,
	"imageGeneration":     true,
	"collabAgentToolCall": true,
	"subAgentActivity":    true,
}

// reportUnrendered logs an item type that reached render with no case for it.
func (tp *turnProgress) reportUnrendered(itemType string) {
	if tp.logger == nil || itemType == "" || itemTypesKnownUnrendered[itemType] {
		return
	}
	if tp.reported == nil {
		tp.reported = map[string]bool{}
	}
	if tp.reported[itemType] {
		return
	}
	tp.reported[itemType] = true
	tp.logger.Warn(
		"app-server sent an item type this build does not render",
		"type", itemType,
		"hint", "the backend may be newer than klein, or the two have drifted",
	)
}

// reportUnhandledMethod logs a notification method classifyNote has no arm for,
// when that method is one the codex protocol does not define either.
//
// It is the message-level twin of reportUnrendered, and exists for the same
// reason: rs-gallium warns on every client notification it does not know
// ("the client may speak a newer app-server protocol than this build
// implements") because both ends of this protocol are hand-written against one
// spec and drift apart quietly — fpt/rs-gallium#49 stayed invisible for exactly
// as long as that took to notice by hand. klein was the half of that pair still
// dropping unknown methods without a word.
//
// The "codex does not define it either" qualifier is what keeps the signal
// readable. codex defines dozens of server notifications klein has nothing to do
// with — the streaming deltas (item/agentMessage/delta, item/reasoning/textDelta,
// item/commandExecution/outputDelta) arrive per token, and klein renders their
// completed items instead. Warning on those would bury the one line that means
// something under the backend's ordinary bookkeeping. A method nobody on either
// side of the generated protocol claims is the real drift shape.
//
// rpc.Notification.Params is the discriminator, since the SDK's method table is
// unexported: the client fills Params with the decoded payload for a method it
// knows and leaves it nil otherwise. It is also nil for a known method whose
// params failed to decode — drift of another kind, and equally worth the line.
// The one false positive it admits is a known method whose payload type is one
// of the SDK's `interface{}` fallbacks *and* which arrives with no params at
// all; that costs a single deduped line, which is the cheaper mistake.
func (tp *turnProgress) reportUnhandledMethod(note rpc.Notification) {
	if tp.logger == nil || note.Method == "" || note.Params != nil {
		return
	}
	if tp.reportedMethods == nil {
		tp.reportedMethods = map[string]bool{}
	}
	if tp.reportedMethods[note.Method] {
		return
	}
	tp.reportedMethods[note.Method] = true
	tp.logger.Warn(
		"app-server sent a notification this build does not handle",
		"method", note.Method,
		"hint", "the backend may be newer than klein, or the two have drifted",
	)
}

// reportRetry notes a transient backend error the app-server is retrying by
// itself. Worth a line: the turn survives, but it stalls for as long as the
// retry takes, and silence there looks like a hung agent.
func (tp *turnProgress) reportRetry(msg string) {
	if tp.logger == nil {
		return
	}
	tp.logger.Warn(
		"app-server hit a transient error and is retrying; the turn is still running",
		"detail", strings.TrimSpace(msg),
	)
}

// reportTokenUsage parses the accounting notification and hands it to an Observer
// that asked for it.
//
// `last` rather than `total` is what reaches ContextWindow's side of the gauge.
// The two are different questions and only one of them fits: the total is the
// thread's cumulative spend across every call, so it climbs past the window
// partway through any real conversation, while `last.inputTokens` is the prompt
// the most recent call actually sent — what the context had to hold. Both are
// carried, so a caller wanting the spend figure still has it, but the field
// names say which is which.
//
// A missing or null modelContextWindow stays zero, meaning "no gauge". The
// backend sends null deliberately when it cannot vouch for the number, and the
// one thing not to do with that is substitute a plausible constant: the result
// looks exactly like a measurement and is not one.
func (tp *turnProgress) reportTokenUsage(raw json.RawMessage) {
	obs, ok := tp.obs.(TokenUsageObserver)
	if !ok {
		return
	}
	var p struct {
		TokenUsage struct {
			// Nullable, and the nullability is the message: a backend that will
			// not vouch for a window sends null rather than omitting the key.
			ModelContextWindow *int `json:"modelContextWindow"`
			Total              struct {
				TotalTokens int `json:"totalTokens"`
			} `json:"total"`
			Last struct {
				InputTokens  int `json:"inputTokens"`
				OutputTokens int `json:"outputTokens"`
			} `json:"last"`
		} `json:"tokenUsage"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		if tp.logger != nil {
			tp.logger.Warn("app-server sent token usage this client could not parse", "error", err)
		}
		return
	}
	usage := TokenUsage{
		LastInputTokens:  p.TokenUsage.Last.InputTokens,
		LastOutputTokens: p.TokenUsage.Last.OutputTokens,
		TotalTokens:      p.TokenUsage.Total.TotalTokens,
	}
	if w := p.TokenUsage.ModelContextWindow; w != nil && *w > 0 {
		usage.ContextWindow = *w
	}
	obs.TokenUsageUpdated(usage)
}

// render emits progress for one ThreadItem, dispatching by variant. completed
// marks an item/completed notification (carrying the outcome) versus an
// item/started announcement. agentMessage (returned as the turn text) and other
// item types (plan, sleep, review-mode, …) are not rendered as progress.
func (tp *turnProgress) render(raw json.RawMessage, completed bool) {
	var it codexItem
	if len(raw) == 0 || json.Unmarshal(raw, &it) != nil {
		return
	}

	switch it.Type {
	case "commandExecution":
		tp.renderCommand(it, completed)
	case "fileChange":
		tp.renderFileChange(it, completed)
	case "mcpToolCall", "dynamicToolCall":
		tp.renderToolCall(it, completed)
	case "webSearch":
		tp.announce(it.ID, toolWebSearch, map[string]any{argQuery: it.Query})
	case "reasoning":
		if completed {
			if s := strings.TrimSpace(strings.Join(it.Summary, "\n")); s != "" {
				tp.obs.ReasoningSummary(s)
			}
		}
	default:
		tp.reportUnrendered(it.Type)
	}
}

func (tp *turnProgress) renderCommand(it codexItem, completed bool) {
	tp.announce(it.ID, toolExec, map[string]any{argCommand: it.Command})
	if !completed {
		return
	}
	tp.obs.ToolCallCompleted(ToolCallResult{
		Name:    toolExec,
		Content: commandResultSummary(it.AggregatedOutput, it.ExitCode),
		IsError: it.Status == statusFailed || (it.ExitCode != nil && *it.ExitCode != 0),
	})
}

func (tp *turnProgress) renderFileChange(it codexItem, completed bool) {
	paths := make([]string, 0, len(it.Changes))
	for _, c := range it.Changes {
		paths = append(paths, strings.TrimSpace(flexText(c.Kind, keyType)+" "+c.Path))
	}
	tp.announce(it.ID, toolApplyPatch, map[string]any{argFiles: paths})
	if !completed {
		return
	}
	tp.obs.ToolCallCompleted(ToolCallResult{
		Name:    toolApplyPatch,
		Content: fmt.Sprintf("%d file(s): %s", len(it.Changes), statusOrDefault(it.Status, "applied")),
		IsError: it.Status == statusFailed,
	})
}

func (tp *turnProgress) renderToolCall(it codexItem, completed bool) {
	name := it.Tool
	if it.Server != "" {
		name = it.Server + "/" + it.Tool
	} else if ns := ptrStr(it.Namespace); ns != "" {
		name = ns + "/" + it.Tool
	}
	tp.announce(it.ID, name, toolCallArgs(it.Arguments))
	if !completed {
		return
	}
	content, isErr := toolCallOutcome(it)
	tp.obs.ToolCallCompleted(ToolCallResult{Name: name, Content: content, IsError: isErr})
}

// toolCallArgs parses a tool call's raw arguments into a map for the Observer.
// A payload that is not a JSON object has nothing useful to be said about its
// shape, so it travels whole under a single "input" key.
//
// Nothing is truncated or summarized here. That was display policy living in the
// client, and it was applied unevenly — dynamic and MCP calls were summarized,
// exec and apply_patch were not — so the same argument read differently
// depending on which kind of call produced it. The caller now decides, once, for
// all of them.
func toolCallArgs(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil {
		return obj
	}
	return map[string]any{"input": compactJSON(raw, 0)}
}

// toolCallOutcome extracts a displayable result + error flag for a completed
// tool call: an explicit error, else the tool's output text, else the status.
func toolCallOutcome(it codexItem) (content string, isErr bool) {
	isErr = it.Status == statusFailed || (it.Success != nil && !*it.Success)
	if msg := flexText(it.Error, "message"); msg != "" {
		return msg, true
	}
	for _, raw := range []json.RawMessage{it.Result, it.Output, it.Content, it.ContentItems} {
		if s := renderToolResult(raw); s != "" {
			return s, isErr
		}
	}
	return statusOrDefault(it.Status, "done"), isErr
}

// renderToolResult turns a raw tool-result payload into a readable string,
// handling a JSON string, MCP-style content items ([{text:…}] or {content:[…]}),
// or arbitrary JSON (compacted). Returns "" when there is nothing to show.
func renderToolResult(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	if texts := contentItemTexts(raw); texts != "" {
		return texts
	}
	return compactJSON(raw, 0)
}

// contentItemTexts joins the "text" fields of MCP-style content items, accepting
// either a bare array or a {content:[…]} wrapper. Returns "" if neither matches.
func contentItemTexts(raw json.RawMessage) string {
	var wrapper struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &wrapper) == nil && len(wrapper.Content) > 0 {
		if s := joinTexts(wrapper.Content); s != "" {
			return s
		}
	}
	return joinTexts(raw)
}

func joinTexts(raw json.RawMessage) string {
	var items []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return ""
	}
	parts := make([]string, 0, len(items))
	for _, it := range items {
		if t := strings.TrimSpace(it.Text); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}

// compactJSON re-encodes raw as single-line JSON, truncated to limit runes (0 =
// no limit). Falls back to the raw string if compaction fails.
func compactJSON(raw json.RawMessage, limit int) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return truncateStr(strings.TrimSpace(string(raw)), limit)
	}
	return truncateStr(buf.String(), limit)
}

// truncateStr shortens s to limit runes with an ellipsis (limit <= 0 = no limit).
func truncateStr(s string, limit int) string {
	if limit <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "…"
}

// announce emits a ToolCallStart for an item the first time it is seen, keyed by
// item id, so a call announced at item/started is not repeated at
// item/completed (and is still shown when only item/completed arrives).
func (tp *turnProgress) announce(id, tool string, args map[string]any) {
	if id != "" {
		if tp.announced[id] {
			return
		}
		tp.announced[id] = true
	}
	tp.obs.ToolCallStarted(ToolCall{Name: tool, Arguments: args})
}

// commandResultSummary renders a command's output followed by its exit status.
// The status goes last so it survives the app layer's tail-truncation of long
// results — the exit code is the part the user most needs to see.
func commandResultSummary(aggregatedOutput *string, exitCode *int) string {
	status := "exit 0"
	if exitCode != nil {
		status = fmt.Sprintf("exit %d", *exitCode)
	}
	if aggregatedOutput == nil || strings.TrimSpace(*aggregatedOutput) == "" {
		return status
	}
	return strings.TrimRight(*aggregatedOutput, "\n") + "\n" + status
}

// statusOrDefault returns status, or fallback when codex omitted it.
func statusOrDefault(status, fallback string) string {
	if status == "" {
		return fallback
	}
	return status
}

func (r *Runner) approvalPolicy() string {
	if r.cfg.ApprovalPolicy != "" {
		return r.cfg.ApprovalPolicy
	}
	return "never"
}

func (r *Runner) sandboxMode() string {
	if r.cfg.SandboxMode != "" {
		return r.cfg.SandboxMode
	}
	return "workspace-write"
}

// Close lets the app-server go: the spawned process is stopped, a dialed one
// merely loses this connection and goes on serving whoever connects next. Safe
// on a nil Runner, and safe to call while a turn is running — that turn ends
// with an error from a connection that is no longer there, which is what
// shutting down means.
//
// It takes clientMu rather than mu on purpose. mu is held for a whole turn, so
// waiting for it would make shutdown wait out the very turn it is stopping.
// Marking the Runner closed is what keeps a turn still in flight from redialing
// its way back to a live server afterwards.
func (r *Runner) Close() error {
	if r == nil {
		return nil
	}
	r.clientMu.Lock()
	client := r.client
	r.client, r.link, r.closed = nil, nil, true
	r.clientMu.Unlock()

	if client == nil {
		return nil
	}
	// Outside the lock: closing can block, and holding clientMu through it would
	// stall every reader for as long as it takes.
	if err := client.Close(); err != nil {
		return fmt.Errorf("close codex client: %w", err)
	}
	return nil
}

// extractText pulls the assistant text out of an item/completed payload's item.
// Codex items carry the text either directly or nested one level under a variant
// key (agent message).
func extractText(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var direct struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &direct) == nil && direct.Text != "" {
		return direct.Text, true
	}
	var wrapper map[string]json.RawMessage
	if json.Unmarshal(raw, &wrapper) != nil || len(wrapper) != 1 {
		return "", false
	}
	for _, inner := range wrapper {
		var nested struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(inner, &nested) == nil && nested.Text != "" {
			return nested.Text, true
		}
	}
	return "", false
}
