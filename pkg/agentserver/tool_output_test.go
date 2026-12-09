package agentserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pmenglund/codex-sdk-go/protocol"
)

// textTools implements DynamicTools only.
type textTools struct{}

func (textTools) Specs() []ToolSpec { return nil }
func (textTools) Call(context.Context, string, map[string]any) (string, error) {
	return "plain", nil
}

// richTools implements RichDynamicTools with a fixed output or error.
type richTools struct {
	out ToolOutput
	err error
}

func (richTools) Specs() []ToolSpec { return nil }
func (r richTools) Call(ctx context.Context, n string, a map[string]any) (string, error) {
	out, err := r.CallOutput(ctx, n, a)
	return out.Text, err
}
func (r richTools) CallOutput(context.Context, string, map[string]any) (ToolOutput, error) {
	return r.out, r.err
}

// wire renders a response the way it goes over the connection.
func wire(t *testing.T, resp *protocol.DynamicToolCallResponse) map[string]any {
	t.Helper()
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func callWith(t *testing.T, tools DynamicTools, structured bool) map[string]any {
	t.Helper()
	p := protocol.DynamicToolCallParams{Tool: "t", Arguments: map[string]any{}}
	if structured {
		f := protocol.DynamicToolResultFormatStructuredContent
		p.SupportedResultFormat = &f
	}
	resp, err := (&toolHandler{tools: tools}).ItemToolCall(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return wire(t, resp)
}

func TestItemToolCallTextOnlyToolsUnchanged(t *testing.T) {
	t.Parallel()
	m := callWith(t, textTools{}, true)
	items := m["contentItems"].([]any)
	if m["success"] != true || len(items) != 1 || items[0].(map[string]any)["text"] != "plain" {
		t.Errorf("response = %v", m)
	}
}

// Images follow the text as inputImage items with a data URL.
func TestItemToolCallSendsImages(t *testing.T) {
	t.Parallel()
	m := callWith(t, richTools{out: ToolOutput{Text: "screen", Images: []ToolImage{
		{Data: "iVBORw0KGgoAAAA"}, {MediaType: "image/webp", Data: "UklGR"}, {Data: ""},
	}}}, false)
	items := m["contentItems"].([]any)
	if len(items) != 3 {
		t.Fatalf("items = %v (the empty image should be skipped)", items)
	}
	first := items[0].(map[string]any)
	if first["type"] != "inputText" || first["text"] != "screen" {
		t.Errorf("first item = %v", first)
	}
	png := items[1].(map[string]any)
	if png["type"] != "inputImage" || png["imageUrl"] != "data:image/png;base64,iVBORw0KGgoAAAA" {
		t.Errorf("png item = %v", png)
	}
	if webp := items[2].(map[string]any); !strings.HasPrefix(webp["imageUrl"].(string), "data:image/webp;base64,") {
		t.Errorf("explicit media type ignored: %v", webp)
	}
}

// Structured content goes out only when the backend says it accepts it.
func TestItemToolCallStructuredOnlyWhenSupported(t *testing.T) {
	t.Parallel()
	tools := richTools{out: ToolOutput{Text: "n=3", Structured: json.RawMessage(`{"n":3}`)}}

	on := callWith(t, tools, true)
	if sc, _ := on["structuredContent"].(map[string]any); sc["n"] != float64(3) || on["contentItems"] != nil {
		t.Errorf("supported: %v", on)
	}
	off := callWith(t, tools, false)
	if off["structuredContent"] != nil || off["contentItems"].([]any)[0].(map[string]any)["text"] != "n=3" {
		t.Errorf("unsupported should fall back to text: %v", off)
	}
}

// A failure is text with success=false, which a backend reading only
// contentItems still shows to the model.
func TestItemToolCallErrorIsText(t *testing.T) {
	t.Parallel()
	m := callWith(t, richTools{err: errors.New("file not found")}, true)
	items := m["contentItems"].([]any)
	if m["success"] != false || items[0].(map[string]any)["text"] != "file not found" || m["errorMessage"] != nil {
		t.Errorf("response = %v", m)
	}
}
