package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/message"
)

const reasoningItem = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"ENC1"}`

// recordingServer answers each POST /responses with the next of the given
// completed outputs, and keeps every request body it was sent.
func recordingServer(t *testing.T, outputs ...string) (*httptest.Server, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		n := len(bodies)
		bodies = append(bodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", completedEvent(outputs[n%len(outputs)]))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []map[string]any { mu.Lock(); defer mu.Unlock(); return bodies }
}

// inputTypes lists a request body's input items by type (role for messages).
func inputTypes(body map[string]any) []string {
	var out []string
	for _, it := range body["input"].([]any) {
		m := it.(map[string]any)
		typ, _ := m["type"].(string)
		if typ == "" || typ == "message" {
			typ = "msg:" + fmt.Sprint(m["role"])
		}
		out = append(out, typ)
	}
	return out
}

// The reasoning that led to a tool call goes back, encrypted content and all,
// immediately before that call in the next request.
func TestReasoningCarriedAcrossToolCall(t *testing.T) {
	t.Parallel()
	srv, bodies := recordingServer(t,
		reasoningItem+`,{"type":"function_call","id":"fc_1","call_id":"call_1","name":"Read","arguments":"{}","status":"completed"}`,
		`{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"done","annotations":[]}]}`,
	)
	c := newTestClient(t, srv.URL)
	history := []message.Message{message.NewChatMessage(message.MessageTypeUser, "read it")}

	call, err := c.ChatWithToolChoice(context.Background(), history, domain.NewToolChoiceAuto(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	history = append(history, call, message.NewToolResultMessage(call.ID(), "contents", ""))
	if _, err := c.ChatWithToolChoice(context.Background(), history, domain.NewToolChoiceAuto(), false, nil); err != nil {
		t.Fatal(err)
	}

	b := bodies()
	if inc := fmt.Sprint(b[0]["include"]); !strings.Contains(inc, "reasoning.encrypted_content") {
		t.Errorf("first request include = %v, want reasoning.encrypted_content", inc)
	}
	want := []string{"msg:user", "reasoning", "function_call", "function_call_output"}
	if got := inputTypes(b[1]); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("second request input = %v, want %v", got, want)
	}
	r := b[1]["input"].([]any)[1].(map[string]any)
	if r["id"] != "rs_1" || r["encrypted_content"] != "ENC1" {
		t.Errorf("replayed reasoning = %v", r)
	}
}

// For a batch the reasoning precedes the first call only; for a text answer
// it precedes the answer.
func TestReasoningPlacementBatchAndText(t *testing.T) {
	t.Parallel()
	srv, bodies := recordingServer(t,
		reasoningItem+`,{"type":"function_call","id":"fc_1","call_id":"c1","name":"Read","arguments":"{}","status":"completed"}`+
			`,{"type":"function_call","id":"fc_2","call_id":"c2","name":"Read","arguments":"{}","status":"completed"}`,
		reasoningItem+`,{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"done","annotations":[]}]}`,
		`{"type":"message","id":"msg_2","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}`,
	)
	c := newTestClient(t, srv.URL)
	ctx := context.Background()
	history := []message.Message{message.NewChatMessage(message.MessageTypeUser, "go")}

	resp, err := c.ChatWithToolChoice(ctx, history, domain.NewToolChoiceAuto(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	batch, ok := resp.(*message.ToolCallBatchMessage)
	if !ok {
		t.Fatalf("got %T, want a batch", resp)
	}
	for _, call := range batch.Calls() { // as ReAct adds them
		history = append(history, call)
	}
	for _, call := range batch.Calls() {
		history = append(history, message.NewToolResultMessage(call.ID(), "r", ""))
	}
	answer, err := c.ChatWithToolChoice(ctx, history, domain.NewToolChoiceAuto(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	history = append(history, answer, message.NewChatMessage(message.MessageTypeUser, "again"))
	if _, err := c.ChatWithToolChoice(ctx, history, domain.NewToolChoiceAuto(), false, nil); err != nil {
		t.Fatal(err)
	}

	want := []string{"msg:user", "reasoning", "function_call", "function_call", "function_call_output",
		"function_call_output", "reasoning", "msg:assistant", "msg:user"}
	if got := inputTypes(bodies()[2]); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("third request input = %v\nwant %v", got, want)
	}
}

// Reasoning from another model, or without encrypted content, is not sent.
func TestReasoningNotReplayedAcrossModelsOrWithoutContent(t *testing.T) {
	t.Parallel()
	c := &OpenAIClient{OpenAICore: &OpenAICore{model: ModelLuna}}
	msg := message.NewChatMessage(message.MessageTypeAssistant, "x")
	msg.SetMetadata(reasoningItemsKey, "["+reasoningItem+"]")
	msg.SetMetadata(reasoningModelKey, ModelSol)
	if got := c.reasoningInputItems(msg); got != nil {
		t.Errorf("replayed %d items from another model", len(got))
	}
	msg.SetMetadata(reasoningModelKey, ModelLuna)
	if got := c.reasoningInputItems(msg); len(got) != 1 {
		t.Errorf("same model: got %d items, want 1", len(got))
	}

	srv, _ := recordingServer(t,
		`{"type":"reasoning","id":"rs_2","summary":[]},{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"a","annotations":[]}]}`)
	c2 := newTestClient(t, srv.URL)
	ans, err := c2.ChatWithToolChoice(context.Background(),
		[]message.Message{message.NewChatMessage(message.MessageTypeUser, "q")}, domain.NewToolChoiceAuto(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ans.Metadata()[reasoningItemsKey]; ok {
		t.Error("kept a reasoning item that has no encrypted content")
	}
}
