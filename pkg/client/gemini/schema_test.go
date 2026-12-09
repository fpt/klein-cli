package gemini

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/genai"

	"github.com/fpt/klein-cli/pkg/message"
)

type schemaTool struct {
	name string
	args []message.ToolArgument
}

func (s schemaTool) RawName() message.ToolName            { return message.ToolName(s.name) }
func (s schemaTool) Name() message.ToolName               { return message.ToolName(s.name) }
func (s schemaTool) Description() message.ToolDescription { return "d" }
func (s schemaTool) Arguments() []message.ToolArgument    { return s.args }
func (s schemaTool) Handler() func(context.Context, message.ToolArgumentValues) (message.ToolResult, error) {
	return nil
}

// Parameters go out as JSON Schema, with a declared nested schema intact and
// nothing guessed from the description.
func TestConvertToolsToGeminiSendsJSONSchema(t *testing.T) {
	t.Parallel()
	tools := map[message.ToolName]message.Tool{
		"Search": schemaTool{name: "Search", args: []message.ToolArgument{
			{Name: "query", Type: "string", Required: true, Description: "what to find"},
			// The old converter turned this into an array of objects.
			{Name: "domains", Type: "array", Description: "Only include results from these domains"},
			{Name: "filters", Type: "array", Properties: map[string]any{"items": map[string]any{
				"type":       "object",
				"properties": map[string]any{"field": map[string]any{"type": "string", "enum": []any{"a", "b"}}},
			}}},
		}},
		"Alpha": schemaTool{name: "Alpha"},
	}
	got := convertToolsToGemini(tools)
	if len(got) != 1 || len(got[0].FunctionDeclarations) != 2 {
		t.Fatalf("got %+v", got)
	}
	decls := got[0].FunctionDeclarations
	if decls[0].Name != "Alpha" || decls[1].Name != "Search" {
		t.Errorf("declarations not in name order: %s, %s", decls[0].Name, decls[1].Name)
	}
	if decls[1].Parameters != nil {
		t.Error("parameters and parametersJsonSchema are mutually exclusive")
	}
	schema := decls[1].ParametersJsonSchema.(map[string]any)
	props := schema["properties"].(map[string]any)
	if !reflect.DeepEqual(schema["required"], []string{"query"}) {
		t.Errorf("required = %v", schema["required"])
	}
	if d := props["domains"].(map[string]any); d["type"] != "array" || d["items"] != nil {
		t.Errorf("domains should be an array with no guessed items: %v", d)
	}
	items := props["filters"].(map[string]any)["items"].(map[string]any)
	field := items["properties"].(map[string]any)["field"].(map[string]any)
	if !reflect.DeepEqual(field["enum"], []any{"a", "b"}) {
		t.Errorf("nested enum lost: %v", field)
	}
}

// Two calls to the same function in one turn are told apart by their ids:
// each id goes back on its call and on its own response.
func TestFunctionCallIDsRoundTrip(t *testing.T) {
	t.Parallel()
	resp := toolCallsFromParts([]*genai.Part{
		{FunctionCall: &genai.FunctionCall{ID: "fc-a", Name: "Read", Args: map[string]any{"file_path": "a"}}},
		{FunctionCall: &genai.FunctionCall{ID: "fc-b", Name: "Read", Args: map[string]any{"file_path": "b"}}},
	})
	batch, ok := resp.(*message.ToolCallBatchMessage)
	if !ok {
		t.Fatalf("got %T", resp)
	}
	calls := batch.Calls()
	if calls[0].ID() != "fc-a" || calls[1].ID() != "fc-b" {
		t.Fatalf("message ids = %s, %s", calls[0].ID(), calls[1].ID())
	}
	history := []message.Message{
		message.NewChatMessage(message.MessageTypeUser, "read both"),
		calls[0], calls[1],
		// results in the opposite order: only the ids pair them correctly
		message.NewToolResultMessage("fc-b", "B", ""),
		message.NewToolResultMessage("fc-a", "A", ""),
	}
	contents, _ := convertMessagesToGemini(history)
	model, user := contents[1], contents[2]
	if model.Parts[0].FunctionCall.ID != "fc-a" || model.Parts[1].FunctionCall.ID != "fc-b" {
		t.Errorf("call ids = %q, %q", model.Parts[0].FunctionCall.ID, model.Parts[1].FunctionCall.ID)
	}
	for _, p := range user.Parts {
		fr := p.FunctionResponse
		want := map[string]string{"fc-a": "A", "fc-b": "B"}[fr.ID]
		if fr.Response["output"] != want {
			t.Errorf("response %q carries %v, want %q", fr.ID, fr.Response["output"], want)
		}
	}

	// A call Gemini gave no id keeps klein's own, and sends none.
	plain := toolCallsFromParts([]*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "LS"}}}).(*message.ToolCallMessage)
	contents, _ = convertMessagesToGemini([]message.Message{plain, message.NewToolResultMessage(plain.ID(), "x", "")})
	if contents[0].Parts[0].FunctionCall.ID != "" || contents[1].Parts[0].FunctionResponse.ID != "" {
		t.Error("sent a function call id Gemini never gave")
	}
}
