package agentserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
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

// elicitation is what klein reads of an MCP server's request for user input. The
// variants differ, but all of them carry a server and a message.
type elicitation struct {
	ServerName      string `json:"serverName"`
	Mode            string `json:"mode"`
	Message         string `json:"message"`
	RequestedSchema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	} `json:"requestedSchema"`
	Meta struct {
		Kind       string                     `json:"codex_approval_kind"`
		NeedsInput bool                       `json:"codex_requires_user_input"`
		ToolParams map[string]json.RawMessage `json:"tool_params"`
	} `json:"_meta"`
}

// asksToCallTool reports whether this is codex asking leave to call an MCP tool,
// which a yes or no answers in full.
func (e elicitation) asksToCallTool() bool {
	return e.Mode == "form" && e.Meta.Kind == "mcp_tool_call" && !e.Meta.NeedsInput &&
		len(e.RequestedSchema.Properties) == 0
}

// maxShown is how much of one part of a question is shown, in characters.
const maxShown = 500

// shown cuts a part of a question to length and escapes what does not print,
// such as a line break, a terminal escape or a change of writing direction. All
// of a question comes from the model or the MCP server, and none of it may pass
// for another part of the prompt or push it off the screen.
func shown(s string) string {
	runes := []rune(s)
	var b strings.Builder
	for _, r := range runes[:min(len(runes), maxShown)] {
		if strconv.IsPrint(r) {
			b.WriteRune(r)
		} else {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		}
	}
	if more := len(runes) - maxShown; more > 0 {
		fmt.Fprintf(&b, "… (%d more characters)", more)
	}
	return b.String()
}

// question describes the call, one argument to a line.
func (e elicitation) question() string {
	var b strings.Builder
	b.WriteString(shown(e.Message) + "  (" + shown(e.ServerName) + ")")
	for _, name := range slices.Sorted(maps.Keys(e.Meta.ToolParams)) {
		b.WriteString("\n      " + shown(name) + ": " + shown(string(e.Meta.ToolParams[name])))
	}
	return b.String()
}

// MCPServerElicitationRequest is called when an MCP server the backend runs
// wants an answer from the user. It is also how codex asks before it calls some
// MCP tools, and that much an approver can decide. Accepting is for this call
// only: codex offers to remember the answer, but nobody was asked about that.
//
// Unlike other approvals this one is declined when there is no approver. The
// call may act on an account elsewhere, outside any sandbox.
func (h *toolHandler) MCPServerElicitationRequest(
	ctx context.Context, p protocol.MCPServerElicitationRequestParams,
) (*protocol.MCPServerElicitationRequestResponse, error) {
	var e elicitation
	err := json.Unmarshal(p, &e)
	if err == nil && h.approver != nil && e.asksToCallTool() {
		if h.approve(ctx, ApprovalRequest{Kind: ApprovalMCPTool, Summary: e.question(), Server: e.ServerName}) {
			return &protocol.MCPServerElicitationRequestResponse{
				Action:  protocol.MCPServerElicitationActionAccept,
				Content: map[string]any{},
			}, nil
		}
	} else {
		h.refused("a question from an MCP server", "server", e.ServerName, "question", e.Message)
	}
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
