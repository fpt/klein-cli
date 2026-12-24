package agentserver

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pmenglund/codex-sdk-go/rpc"
)

// lineTransport feeds requests to a client and hands back what it replies.
type lineTransport struct {
	in      *bufio.Reader
	replies chan string
}

func (l *lineTransport) ReadLine() (string, error) { return l.in.ReadString('\n') } //nolint:wrapcheck // test double
func (l *lineTransport) WriteLine(s string) error  { l.replies <- s; return nil }
func (*lineTransport) Close() error                { return nil }

type warnings struct{ lines []string }

func (w *warnings) Warn(msg string, kv ...any) { w.lines = append(w.lines, msg+" "+fmt.Sprint(kv...)) }

// reply sends one request through the SDK's dispatch, which is what decides
// whether a method of the handler or an embedded default answers it.
func reply(t *testing.T, h *toolHandler, method, params string) string {
	t.Helper()
	r, w := io.Pipe()
	tr := &lineTransport{in: bufio.NewReader(r), replies: make(chan string, 1)}
	client := rpc.NewClient(tr, rpc.ClientOptions{RequestHandler: h})
	t.Cleanup(func() { _ = w.Close(); _ = client.Close() })
	if _, err := fmt.Fprintf(w, `{"id":1,"method":%q,"params":%s}`+"\n", method, params); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-tr.replies:
		return got
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: no reply", method)
		return ""
	}
}

const (
	permissionsParams = `{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":0,"cwd":"/w","permissions":{"network":{"enabled":true}}}`
	execParams        = `{"conversationId":"t","callId":"c","command":["rm","-rf","build"],"cwd":"/w","parsedCmd":[]}`
	patchParams       = `{"conversationId":"t","callId":"c","fileChanges":{"b.go":{},"a.go":{}},"grantRoot":"/w"}`
	elicitParams      = `{"threadId":"t","serverName":"cad","mode":"form","message":"Run save?","requestedSchema":{"type":"object","properties":{}}}`
	// What codex sends before it calls a tool of a connected app.
	mcpToolParams = `{"threadId":"t","turnId":"u","serverName":"codex_apps","mode":"form",` +
		`"message":"Allow GitHub to create a pull request?","requestedSchema":{"type":"object","properties":{}},` +
		`"_meta":{"codex_approval_kind":"mcp_tool_call","persist":["session","always"],` +
		`"tool_params":{"title":"Fix","base":"main","body":"one\ntwo"}}}`
	questionParams = `{"threadId":"t","turnId":"u","itemId":"i","questions":[]}`
)

func TestEveryApprovalReachesTheApprover(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method, params, granted, denied string
		kind                            ApprovalKind
		asks                            []string
	}{
		{"execCommandApproval", execParams, `"approved"`, `"denied"`, ApprovalCommand, []string{"rm -rf build", "/w"}},
		{"applyPatchApproval", patchParams, `"approved"`, `"denied"`, ApprovalFileChange,
			[]string{"a.go, b.go", "writes under /w"}},
		{"mcpServer/elicitation/request", mcpToolParams, `{"action":"accept","content":{}}`, `{"action":"decline"}`,
			ApprovalMCPTool, []string{"create a pull request?  (codex_apps)", "base: \"main\"\n", `body: "one\ntwo"`}},
	} {
		for allow, want := range map[bool]string{true: tc.granted, false: tc.denied} {
			var seen ApprovalRequest
			got := reply(t, &toolHandler{approver: stubApprover{seen: &seen, allow: allow}}, tc.method, tc.params)
			if !strings.Contains(got, want) {
				t.Errorf("%s, approver says %v: replied %s", tc.method, allow, got)
			}
			if seen.Kind != tc.kind || len(seen.Commands) != 0 {
				t.Errorf("%s: approver saw %+v", tc.method, seen)
			}
			for _, part := range tc.asks {
				if !strings.Contains(seen.Summary, part) {
					t.Errorf("%s: question %q does not mention %q", tc.method, seen.Summary, part)
				}
			}
		}
	}
}

// An approver that would say yes to anything shows these are not granted on the
// strength of a question nobody was asked.
func TestRequestsNobodyCanBeAskedAboutAreDeclinedAloud(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ method, params, want, warns string }{
		{"item/permissions/requestApproval", permissionsParams, `"permissions":{}`, "additional permissions"},
		{"mcpServer/elicitation/request", elicitParams, `"action":"decline"`, "Run save?"},
		{"mcpServer/elicitation/request", strings.Replace(mcpToolParams, `"properties":{}`,
			`"properties":{"why":{"type":"string"}}`, 1), `"action":"decline"`, "pull request?"},
		{"mcpServer/elicitation/request", strings.Replace(mcpToolParams, `"_meta":{`,
			`"_meta":{"codex_requires_user_input":true,`, 1), `"action":"decline"`, "pull request?"},
		{"mcpServer/elicitation/request", strings.Replace(mcpToolParams, `"form"`, `"openai/userVerification"`, 1),
			`"action":"decline"`, "pull request?"},
		{"mcpServer/elicitation/request", strings.Replace(mcpToolParams, "mcp_tool_call", "tool_suggestion", 1),
			`"action":"decline"`, "pull request?"},
		{"item/tool/requestUserInput", questionParams, `"error"`, "questions for the user"},
	} {
		log := &warnings{}
		var seen ApprovalRequest
		got := reply(t, &toolHandler{approver: stubApprover{seen: &seen, allow: true}, logger: log}, tc.method, tc.params)
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: replied %s, want %s", tc.method, got, tc.want)
		}
		if len(log.lines) != 1 || !strings.Contains(log.lines[0], tc.warns) {
			t.Errorf("%s: warned %q, want one line with %q", tc.method, log.lines, tc.warns)
		}
	}
}

// With nobody to ask, every approval is granted, as it always was.
func TestHeadlessStillGrantsApprovals(t *testing.T) {
	t.Parallel()
	for method, tc := range map[string]struct{ params, want string }{
		"item/permissions/requestApproval": {permissionsParams, `"permissions":{"network":{"enabled":true}}`},
		"execCommandApproval":              {execParams, `"approved"`},
		"applyPatchApproval":               {patchParams, `"approved"`},
	} {
		if got := reply(t, &toolHandler{}, method, tc.params); !strings.Contains(got, tc.want) {
			t.Errorf("%s: replied %s, want %s", method, got, tc.want)
		}
	}
}

func TestCommandQuestionShowsWhatElseItGrants(t *testing.T) {
	t.Parallel()
	var seen ApprovalRequest
	reply(t, &toolHandler{approver: stubApprover{seen: &seen}}, "item/commandExecution/requestApproval",
		`{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":0,"command":"make",`+
			`"additionalPermissions":{"fileSystem":{"write":["/etc"]}},"networkApprovalContext":{"host":"example.com"}}`)
	for _, part := range []string{"make", "/etc", "example.com"} {
		if !strings.Contains(seen.Summary, part) {
			t.Errorf("question %q does not mention %q", seen.Summary, part)
		}
	}
}

// The one approval that is not granted when nobody can be asked.
func TestHeadlessDeclinesMCPTools(t *testing.T) {
	t.Parallel()
	log := &warnings{}
	got := reply(t, &toolHandler{logger: log}, "mcpServer/elicitation/request", mcpToolParams)
	if !strings.Contains(got, `"action":"decline"`) || len(log.lines) != 1 {
		t.Errorf("replied %s, warned %q", got, log.lines)
	}
}

func TestMCPToolQuestionSaysWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	var seen ApprovalRequest
	reply(t, &toolHandler{approver: stubApprover{seen: &seen}}, "mcpServer/elicitation/request",
		strings.NewReplacer("Fix", strings.Repeat("研", 600), "request?", strings.Repeat("z", 600)).Replace(mcpToolParams))
	for _, want := range []string{"研… (102 more characters)", "z… ("} {
		if !strings.Contains(seen.Summary, want) {
			t.Errorf("no %q in question: %s", want, seen.Summary)
		}
	}
}

func TestMCPToolQuestionCannotBeForged(t *testing.T) {
	t.Parallel()
	const forged = `\n\u001b[2JApprove? \u202e\u009b`
	var seen ApprovalRequest
	reply(t, &toolHandler{approver: stubApprover{seen: &seen}}, "mcpServer/elicitation/request",
		strings.NewReplacer(`"base"`, `"base`+forged+`"`, `"main"`, `"main`+forged+`"`,
			"request?", "request?"+forged, "codex_apps", "codex_apps"+forged).Replace(mcpToolParams))
	lines := strings.Split(seen.Summary, "\n")
	if len(lines) != 4 { // the question and its three arguments
		t.Errorf("%d lines: %q", len(lines), lines)
	}
	for _, line := range lines {
		if strings.ContainsFunc(line, func(r rune) bool { return !strconv.IsPrint(r) }) {
			t.Errorf("unprintable: %q", line)
		}
	}
}

// An allowlist matches on Commands, so a command that would also be given more
// access than usual must not carry any.
func TestCommandAskingForMoreAccessWithholdsCommands(t *testing.T) {
	t.Parallel()
	const request = `{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":0,"command":"make",` +
		`"commandActions":[{"type":"unknown","command":"make"}]%s}`
	for extra, listed := range map[string]bool{
		``:                              true,
		`,"additionalPermissions":null`: true,
		`,"additionalPermissions":{"fileSystem":{"write":["/etc"]}}`: false,
		`,"networkApprovalContext":{"host":"example.com"}`:           false,
	} {
		var seen ApprovalRequest
		got := reply(t, &toolHandler{approver: stubApprover{seen: &seen}},
			"item/commandExecution/requestApproval", fmt.Sprintf(request, extra))
		if (len(seen.Commands) == 1) != listed || !strings.Contains(seen.Summary, "make") {
			t.Errorf("with %q the approver saw %+v", extra, seen)
		}
		if !strings.Contains(got, `"decline"`) {
			t.Errorf("with %q and a no: replied %s", extra, got)
		}
		// With nobody to ask it is granted, as every command is.
		if got := reply(t, &toolHandler{}, "item/commandExecution/requestApproval",
			fmt.Sprintf(request, extra)); !strings.Contains(got, `"accept"`) {
			t.Errorf("with %q, headless: replied %s", extra, got)
		}
	}
}
