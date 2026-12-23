package agentserver

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/pmenglund/codex-sdk-go/protocol"
)

var reviewApproved = protocol.MustReviewDecision("approved")

// refused says on the caller's log that a request was turned down without anyone
// being asked. The backend carries on and may never mention it, so this is the
// only sign the user gets.
func (h *toolHandler) refused(what string, keysAndValues ...any) {
	if h.logger != nil {
		h.logger.Warn("declined a backend request klein cannot ask about yet: "+what, keysAndValues...)
	}
}

// requestDetail renders an untyped part of a request for the question about it,
// or nothing when the request does not have it.
func requestDetail(label string, value any) string {
	if value == nil {
		return ""
	}
	data, err := json.Marshal(value)
	if err != nil {
		return "  [" + label + "]"
	}
	return "  [" + label + ": " + string(data) + "]"
}

// elicitationSummary picks out what is worth logging. The variants differ, but
// all of them carry these two.
func elicitationSummary(p protocol.MCPServerElicitationRequestParams) (server, message string) {
	var known struct {
		ServerName string `json:"serverName"`
		Message    string `json:"message"`
	}
	_ = json.Unmarshal(p, &known) // a log line; what is missing stays blank
	return known.ServerName, known.Message
}

// ExecCommandApproval is the older protocol's command approval. The command goes
// to the approver as summary only: what an allowlist matches is a command with
// its shell wrapper stripped, which this request does not promise.
func (h *toolHandler) ExecCommandApproval(
	ctx context.Context, p protocol.ExecCommandApprovalParams,
) (*protocol.ExecCommandApprovalResponse, error) {
	summary := strings.Join(p.Command, " ")
	if p.Cwd != "" {
		summary += "  (in " + p.Cwd + ")"
	}
	if h.approve(ctx, ApprovalRequest{Kind: ApprovalCommand, Summary: summary}) {
		return &protocol.ExecCommandApprovalResponse{Decision: reviewApproved}, nil
	}
	return h.RejectingApprovalHandler.ExecCommandApproval(ctx, p) //nolint:wrapcheck // a fixed answer, never an error
}

// ApplyPatchApproval is the older protocol's file-change approval.
func (h *toolHandler) ApplyPatchApproval(
	ctx context.Context, p protocol.ApplyPatchApprovalParams,
) (*protocol.ApplyPatchApprovalResponse, error) {
	paths := make([]string, 0, len(p.FileChanges))
	for path := range p.FileChanges {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	summary := "change " + strings.Join(paths, ", ")
	if len(paths) == 0 {
		summary = "apply proposed file changes"
	}
	// Approving would open the whole directory for the session, not just these
	// files, so the question has to say so.
	if root := ptrStr(p.GrantRoot); root != "" {
		summary += "  (and allow writes under " + root + " for the rest of the session)"
	}
	if reason := ptrStr(p.Reason); reason != "" {
		summary += "  — " + reason
	}
	if h.approve(ctx, ApprovalRequest{Kind: ApprovalFileChange, Summary: summary}) {
		return &protocol.ApplyPatchApprovalResponse{Decision: reviewApproved}, nil
	}
	return h.RejectingApprovalHandler.ApplyPatchApproval(ctx, p) //nolint:wrapcheck // a fixed answer, never an error
}

// ItemPermissionsRequestApproval is called when the backend wants more access
// than its sandbox gives it. No ApprovalKind describes that, so an approver
// cannot be asked, and granting it unasked would widen the sandbox silently.
func (h *toolHandler) ItemPermissionsRequestApproval(
	ctx context.Context, p protocol.PermissionsRequestApprovalParams,
) (*protocol.PermissionsRequestApprovalResponse, error) {
	if h.approver == nil {
		return &protocol.PermissionsRequestApprovalResponse{Permissions: p.Permissions}, nil
	}
	h.refused("additional permissions", "reason", ptrStr(p.Reason))
	return h.RejectingApprovalHandler.ItemPermissionsRequestApproval(ctx, p) //nolint:wrapcheck // a fixed answer, never an error
}

// MCPServerElicitationRequest is called when an MCP server the backend runs
// wants an answer from the user, which is also how codex asks before it calls
// some MCP tools.
func (h *toolHandler) MCPServerElicitationRequest(
	_ context.Context, p protocol.MCPServerElicitationRequestParams,
) (*protocol.MCPServerElicitationRequestResponse, error) {
	server, message := elicitationSummary(p)
	h.refused("a question from an MCP server", "server", server, "question", message)
	return &protocol.MCPServerElicitationRequestResponse{
		Action: protocol.MCPServerElicitationActionDecline,
	}, nil
}

// McpServerElicitationRequest is the SDK's older spelling of the same method.
func (h *toolHandler) McpServerElicitationRequest(
	ctx context.Context, p protocol.MCPServerElicitationRequestParams,
) (*protocol.MCPServerElicitationRequestResponse, error) {
	return h.MCPServerElicitationRequest(ctx, p)
}

// ItemToolRequestUserInput is called when the model has questions for the user.
// The response has no way to say "declined", and answers must not be made up, so
// this one is an error.
func (h *toolHandler) ItemToolRequestUserInput(
	_ context.Context, p protocol.ToolRequestUserInputParams,
) (*protocol.ToolRequestUserInputResponse, error) {
	h.refused("questions for the user", "questions", len(p.Questions))
	return nil, errors.New("klein cannot ask the user questions")
}
