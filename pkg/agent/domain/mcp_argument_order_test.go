package domain

import (
	"slices"
	"testing"

	mcpapi "github.com/mark3labs/mcp-go/mcp"
)

// The clients build a schema's `required` list in Arguments order, and that is
// part of the prompt prefix a server caches, so the order must not change
// between requests.
func TestMCPToolAdapterArgumentsAreInNameOrder(t *testing.T) {
	t.Parallel()
	want := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot"}
	props := make(map[string]any, len(want))
	for _, name := range want {
		props[name] = map[string]any{"type": "string"}
	}
	adapter := NewMCPToolAdapter(mcpapi.Tool{
		Name:        "search",
		InputSchema: mcpapi.ToolInputSchema{Properties: props, Required: want},
	}, "test", nil)

	for range 20 {
		var got []string
		for _, arg := range adapter.Arguments() {
			if !arg.Required {
				t.Errorf("%s: Required = false, want true", arg.Name)
			}
			got = append(got, string(arg.Name))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("argument order = %v, want %v", got, want)
		}
	}
}
