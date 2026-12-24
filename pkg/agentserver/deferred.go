package agentserver

import (
	"context"

	"github.com/pmenglund/codex-sdk-go/protocol"
	"github.com/pmenglund/codex-sdk-go/rpc"
)

// deferringHandler is the toolHandler a connection is given. It answers whatever
// may wait — on a person, or on a tool that runs for minutes — outside the SDK's
// request workers. There are only a few of those, so with them occupied by tool
// calls an approval request would sit unread, and a turn that needs the user
// would look like one that hangs.
//
// The SDK bounds how many replies can be outstanding and refuses the excess. It
// cancels a request's context when the backend resolves the request itself or
// the connection closes, and drops an answer that comes after that.
type deferringHandler struct {
	*toolHandler
}

// later answers a request with fn, off the worker that delivered it.
func later[P, R any](fn func(context.Context, P) (R, error), params P) (R, error) {
	return rpc.DeferServerResponse(func(ctx context.Context) (R, error) { //nolint:wrapcheck // the SDK's own sentinel
		return fn(ctx, params)
	})
}

func (h deferringHandler) ItemToolCall(
	_ context.Context, p protocol.DynamicToolCallParams,
) (*protocol.DynamicToolCallResponse, error) {
	return later(h.toolHandler.ItemToolCall, p)
}

func (h deferringHandler) ItemCommandExecutionRequestApproval(
	_ context.Context, p protocol.CommandExecutionRequestApprovalParams,
) (*protocol.CommandExecutionRequestApprovalResponse, error) {
	return later(h.toolHandler.ItemCommandExecutionRequestApproval, p)
}

func (h deferringHandler) ItemFileChangeRequestApproval(
	_ context.Context, p protocol.FileChangeRequestApprovalParams,
) (*protocol.FileChangeRequestApprovalResponse, error) {
	return later(h.toolHandler.ItemFileChangeRequestApproval, p)
}

func (h deferringHandler) ExecCommandApproval(
	_ context.Context, p protocol.ExecCommandApprovalParams,
) (*protocol.ExecCommandApprovalResponse, error) {
	return later(h.toolHandler.ExecCommandApproval, p)
}

func (h deferringHandler) ApplyPatchApproval(
	_ context.Context, p protocol.ApplyPatchApprovalParams,
) (*protocol.ApplyPatchApprovalResponse, error) {
	return later(h.toolHandler.ApplyPatchApproval, p)
}

func (h deferringHandler) MCPServerElicitationRequest(
	_ context.Context, p protocol.MCPServerElicitationRequestParams,
) (*protocol.MCPServerElicitationRequestResponse, error) {
	return later(h.toolHandler.MCPServerElicitationRequest, p)
}

// McpServerElicitationRequest is the SDK's older spelling of the same method.
func (h deferringHandler) McpServerElicitationRequest(
	ctx context.Context, p protocol.MCPServerElicitationRequestParams,
) (*protocol.MCPServerElicitationRequestResponse, error) {
	return h.MCPServerElicitationRequest(ctx, p)
}
