package domain

import (
	"context"
	"testing"

	"github.com/fpt/klein-cli/pkg/message"
	mcpapi "github.com/mark3labs/mcp-go/mcp"
)

// fakeMCPClient answers every CallTool with a fixed result.
type fakeMCPClient struct {
	MCPClient
	result *mcpapi.CallToolResult
}

func (f *fakeMCPClient) CallTool(context.Context, mcpapi.CallToolRequest) (*mcpapi.CallToolResult, error) {
	return f.result, nil
}

// A perception server (a screenshot tool) returns its description first and
// the picture after it; the handler must keep both, or a vision model is blind.
func TestMCPToolHandlerKeepsImages(t *testing.T) {
	client := &fakeMCPClient{result: &mcpapi.CallToolResult{Content: []mcpapi.Content{
		mcpapi.NewTextContent("Screen 1336x752. frame_id=f1"),
		mcpapi.NewImageContent("iVBORw0KGgoAAAA", "image/png"),
	}}}
	tool := NewMCPToolAdapter(mcpapi.Tool{Name: "android_observe"}, "nautilus", client)

	res, err := tool.Handler()(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Screen 1336x752. frame_id=f1" {
		t.Errorf("text = %q", res.Text)
	}
	if len(res.Images) != 1 || res.Images[0] != "iVBORw0KGgoAAAA" {
		t.Errorf("images = %v, want the one PNG", res.Images)
	}
}

func TestMCPToolHandlerTextOnlyHasNoImages(t *testing.T) {
	client := &fakeMCPClient{result: &mcpapi.CallToolResult{Content: []mcpapi.Content{
		mcpapi.NewTextContent("Tapped (0.5, 0.5)."),
	}}}
	res, err := NewMCPToolAdapter(mcpapi.Tool{Name: "android_tap"}, "nautilus", client).Handler()(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Tapped (0.5, 0.5)." || len(res.Images) != 0 {
		t.Errorf("result = %+v", res)
	}
}

func TestExtractImagesFromMCPResultOrderAndPointers(t *testing.T) {
	img2 := mcpapi.NewImageContent("BBBB", "image/jpeg")
	got := extractImagesFromMCPResult(&mcpapi.CallToolResult{Content: []mcpapi.Content{
		mcpapi.NewImageContent("AAAA", "image/png"),
		mcpapi.NewTextContent("between"),
		&img2,
	}})
	if len(got) != 2 || got[0] != "AAAA" || got[1] != "BBBB" {
		t.Errorf("images = %v", got)
	}
	if extractImagesFromMCPResult(nil) != nil {
		t.Error("nil result should give no images")
	}
}

// Every text item reaches the model, not only the first.
func TestMCPToolHandlerJoinsAllText(t *testing.T) {
	client := &fakeMCPClient{result: &mcpapi.CallToolResult{Content: []mcpapi.Content{
		mcpapi.NewTextContent("first"),
		mcpapi.NewImageContent("AAAA", "image/png"),
		mcpapi.NewTextContent("second"),
	}}}
	res, err := NewMCPToolAdapter(mcpapi.Tool{Name: "t"}, "s", client).Handler()(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "first\nsecond" {
		t.Errorf("text = %q, want both parts", res.Text)
	}
	if len(res.Images) != 1 {
		t.Errorf("images = %v", res.Images)
	}
}

// A failed call comes back as an error result, with its message when it has one.
func TestMCPToolHandlerIsError(t *testing.T) {
	for _, tc := range []struct {
		content []mcpapi.Content
		want    string
	}{
		{[]mcpapi.Content{mcpapi.NewTextContent("file not found")}, "file not found"},
		{nil, "tool execution failed"},
	} {
		client := &fakeMCPClient{result: &mcpapi.CallToolResult{IsError: true, Content: tc.content}}
		res, err := NewMCPToolAdapter(mcpapi.Tool{Name: "t"}, "s", client).Handler()(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Error != tc.want || res.Text != "" {
			t.Errorf("result = %+v, want Error %q", res, tc.want)
		}
	}
}

// An error result keeps its images: a screenshot of the failure is evidence.
func TestMCPToolHandlerIsErrorKeepsImages(t *testing.T) {
	client := &fakeMCPClient{result: &mcpapi.CallToolResult{IsError: true, Content: []mcpapi.Content{
		mcpapi.NewTextContent("element not found"),
		mcpapi.NewImageContent("AAAA", "image/png"),
	}}}
	res, err := NewMCPToolAdapter(mcpapi.Tool{Name: "t"}, "s", client).Handler()(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Error != "element not found" || len(res.Images) != 1 || res.Images[0] != "AAAA" {
		t.Errorf("result = %+v, want the error and its image", res)
	}
}

func TestMCPToolAdapterRequiresApproval(t *testing.T) {
	yes, no := true, false
	ann := func(readOnly, destructive *bool) mcpapi.ToolAnnotation {
		return mcpapi.ToolAnnotation{ReadOnlyHint: readOnly, DestructiveHint: destructive}
	}
	cases := []struct {
		name   string
		policy string
		ann    mcpapi.ToolAnnotation
		want   bool
	}{
		{"auto, no annotations: runs as before", MCPApprovalAuto, mcpapi.ToolAnnotation{}, false},
		{"auto, destructive: asks", MCPApprovalAuto, ann(nil, &yes), true},
		{"auto, explicitly not destructive", MCPApprovalAuto, ann(nil, &no), false},
		{"auto, read-only outranks destructive", MCPApprovalAuto, ann(&yes, &yes), false},
		{"auto, not read-only but destructive", MCPApprovalAuto, ann(&no, &yes), true},
		{"always asks even for read-only", MCPApprovalAlways, ann(&yes, nil), true},
		{"never ignores destructive", MCPApprovalNever, ann(nil, &yes), false},
	}
	for _, tc := range cases {
		a := NewMCPToolAdapter(mcpapi.Tool{Name: "t", Annotations: tc.ann}, "s", nil)
		a.SetApprovalPolicy(tc.policy)
		if got := a.RequiresApproval(); got != tc.want {
			t.Errorf("%s: RequiresApproval = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A nested property schema reaches the clients whole; one using $ref (which
// would dangle outside the tool's root schema) falls back to type+description.
func TestMCPToolAdapterArgumentsKeepFullSchema(t *testing.T) {
	tool := mcpapi.Tool{Name: "t", InputSchema: mcpapi.ToolInputSchema{
		Type: "object",
		Properties: map[string]any{
			"tags": map[string]any{"type": "array", "description": "labels", "items": map[string]any{"type": "string"}},
			"opts": map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"$ref": "#/$defs/X"}}},
		},
	}}
	byName := map[string]message.ToolArgument{}
	for _, a := range NewMCPToolAdapter(tool, "s", nil).Arguments() {
		byName[string(a.Name)] = a
	}
	items, _ := byName["tags"].Properties["items"].(map[string]any)
	if items["type"] != "string" {
		t.Errorf("tags items lost: %v", byName["tags"].Properties)
	}
	if byName["opts"].Properties != nil || byName["opts"].Type != "object" {
		t.Errorf("a $ref schema should fall back to the reduced form: %+v", byName["opts"])
	}
}
