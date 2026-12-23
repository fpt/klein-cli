package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const workerProfile = `
[llm]
backend = "codex"

[profiles.local]
backend        = "openai"
model          = "local-model"
base_url       = "http://localhost:8080/v1"
context_window = 32768
vision         = false

[subagent]
profile   = "local"
mcp_tools = ["godevmcp:*"]
`

func loadTOML(t *testing.T, body string) *Settings {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSubagentProfile_Loads(t *testing.T) {
	t.Parallel()
	s := loadTOML(t, workerProfile)
	if err := ValidateSettings(s); err != nil {
		t.Fatal(err)
	}
	p, ok := s.SubagentLLM()
	if !ok || p.Model != "local-model" || p.ContextWindow != 32768 || p.Vision == nil || *p.Vision {
		t.Errorf("SubagentLLM() = %+v, %v", p, ok)
	}
	if s.Subagent.Parallel() != 1 || s.Subagent.ReportLimit() != DefaultReportMaxChars {
		t.Errorf("defaults: parallel %d, report %d", s.Subagent.Parallel(), s.Subagent.ReportLimit())
	}
}

func TestSubagentProfile_Rejected(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, from, to, want string }{
		{"missing profile", `profile   = "local"`, `profile = "nope"`, "[profiles.nope]"},
		{"whole-agent worker", `backend        = "openai"`, `backend = "codex"`, "profiles.local.backend"},
		{"no model", `model          = "local-model"`, ``, "profiles.local.model"},
		{"unset key", `vision         = false`, `api_key_env = "KLEIN_TEST_UNSET_KEY"`, "KLEIN_TEST_UNSET_KEY"},
		{"too parallel", `[subagent]`, "[subagent]\nmax_parallel = 4", "max_parallel"},
		{"bare mcp tool", `"godevmcp:*"`, `"godevmcp"`, "server:tool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := strings.Replace(workerProfile, tc.from, tc.to, 1)
			if body == workerProfile {
				t.Fatal("the case changes nothing")
			}
			err := ValidateSettings(loadTOML(t, body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
	// An unused profile is not checked: its key may live on another machine.
	unused := strings.Replace(workerProfile, `profile   = "local"`, "", 1) + "\n[profiles.other]\nbackend = \"gemini\"\n"
	if err := ValidateSettings(loadTOML(t, unused)); err != nil {
		t.Errorf("unused profile: %v", err)
	}
}
