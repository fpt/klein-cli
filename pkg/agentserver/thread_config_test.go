package agentserver

import (
	"reflect"
	"testing"
)

func TestThreadParams_Config(t *testing.T) {
	t.Parallel()
	servers := map[string]any{"a": map[string]any{argCommand: "x"}}
	features := map[string]any{"f": true}
	for name, tc := range map[string]struct {
		want any
		cfg  Config
	}{
		"nothing to configure": {nil, Config{}},
		"servers only":         {map[string]any{"mcp_servers": servers}, Config{MCPServers: servers}},
		"servers and more": {
			map[string]any{"mcp_servers": servers, "features": features},
			Config{MCPServers: servers, ThreadConfig: map[string]any{"features": features}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &Runner{cfg: tc.cfg}
			if got := r.threadParams("")["config"]; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("config = %v, want %v", got, tc.want)
			}
			if _, leaked := tc.cfg.ThreadConfig["mcp_servers"]; leaked {
				t.Error("the caller's map was changed")
			}
		})
	}
}
