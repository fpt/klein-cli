// Package domain defines the core agent interfaces and types shared across the
// app, client, and backend layers, free of any concrete infrastructure deps.
package domain

import (
	"context"

	"github.com/fpt/klein-cli/pkg/agent/events"
)

// BackendRunner runs a whole conversation turn via an external agent process
// (e.g. the codex app-server). When an Agent has one set, Invoke routes the
// entire turn here instead of the ReAct loop: the external agent runs its own
// reasoning + tool loop and klein takes back the final text.
//
// threadID is empty for a session's first turn; RunTurn returns the (created)
// thread id to persist for continuation.
//
// emit surfaces intermediate activity (commands the backend runs, reasoning,
// file changes, tool calls) as it streams in, so callers can show progress the
// same way the ReAct loop does. It may be nil (progress is then discarded) and
// must be safe to call from the goroutine draining the backend.
type BackendRunner interface {
	RunTurn(
		ctx context.Context, threadID, prompt, developerInstructions string, emit func(events.EventType, any),
	) (newThreadID, response string, err error)
}

// AgentBackend lazily provisions the external process backing a whole-agent
// backend. The app layer depends only on this interface; the concrete
// implementation (codex) is injected from the composition root, keeping the
// app layer free of any concrete backend dependency.
//
// One that also implements SharedBackend does not offer the agent's tools.
type AgentBackend interface {
	// EnsureBackendProcess starts (or reuses) the backend process for workingDir
	// and returns the turn runner plus a cleanup func. Both are non-nil on
	// success; the caller must invoke cleanup when the agent is done.
	//
	// tools are the agent's own contribution to what the backend may call. They
	// come from the agent because they act on it, which is why a backend shared
	// between agents cannot offer them.
	EnsureBackendProcess(ctx context.Context, workingDir string, tools ...ToolManager) (BackendRunner, func(), error)
}

// SharedBackend is an AgentBackend whose one process serves many agents.
type SharedBackend interface {
	AgentBackend
	// DropsAgentTools reports that EnsureBackendProcess ignores its tools.
	DropsAgentTools() bool
}
