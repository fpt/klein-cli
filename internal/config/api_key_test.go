package config

import (
	"strings"
	"testing"
)

// TestValidateAPIKey pins the key rules ValidateSettings shares with the
// client factory: a base_url from settings never requires the provider's own
// key variable, and api_key_env replaces it.
// Names of environment variables, not credentials.
const (
	setKey   = "SET_KEY"
	unsetKey = "LOCAL_LLM_API_KEY"
)

func TestValidateAPIKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv(unsetKey, "")
	t.Setenv(setKey, "k")

	cases := []struct {
		name    string
		llm     LLMSettings
		wantErr string // "" = valid
	}{
		{"openai needs its key", LLMSettings{Backend: DefaultBackend}, "OPENAI_API_KEY"},
		{"anthropic needs its key", LLMSettings{Backend: "anthropic"}, "ANTHROPIC_API_KEY"},
		{"base_url needs no key", LLMSettings{Backend: DefaultBackend, BaseURL: "http://localhost:8080/v1"}, ""},
		{"anthropic base_url needs no key", LLMSettings{Backend: "anthropic", BaseURL: "http://localhost:8080"}, ""},
		{"api_key_env set", LLMSettings{Backend: DefaultBackend, BaseURL: "http://x/v1", APIKeyEnv: setKey}, ""},
		{"api_key_env without base_url", LLMSettings{Backend: DefaultBackend, APIKeyEnv: setKey}, ""},
		{"api_key_env unset", LLMSettings{Backend: DefaultBackend, BaseURL: "http://x/v1", APIKeyEnv: unsetKey}, unsetKey},
		{"gemini base_url needs api_key_env", LLMSettings{Backend: "gemini", BaseURL: "http://x"}, "api_key_env"},
		{"gemini base_url with api_key_env", LLMSettings{Backend: "gemini", BaseURL: "http://x", APIKeyEnv: setKey}, ""},
		{"app-server needs nothing", LLMSettings{Backend: BackendAppServer}, ""},
	}
	for _, tc := range cases {
		err := validateAPIKey(tc.llm)
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%s: unexpected error %v", tc.name, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: err = %v, want one mentioning %s", tc.name, err, tc.wantErr)
		}
	}
}
