package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/pkg/message"
)

// Ambient credentials a developer plausibly has exported. None of them may
// reach a server named by llm.base_url.
const (
	leakOpenAIKey     = "sk-real-openai-key"
	leakOpenAIAdmin   = "sk-real-admin-key"
	leakAnthropicKey  = "sk-ant-real-key"
	leakAnthropicAuth = "real-auth-token"
	leakCustomHeader  = "real-custom-secret"

	keyVar = "LOCAL_LLM_API_KEY" // the name of a variable, not a credential
)

func plantAmbientCredentials(t *testing.T) {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", leakOpenAIKey)
	t.Setenv("OPENAI_ADMIN_KEY", leakOpenAIAdmin)
	t.Setenv("OPENAI_ORG_ID", "org-real")
	t.Setenv("OPENAI_PROJECT_ID", "proj-real")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Proxy-Auth: "+leakCustomHeader)
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:1/should-not-be-used")
	t.Setenv("ANTHROPIC_API_KEY", leakAnthropicKey)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", leakAnthropicAuth)
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1/should-not-be-used")
}

// headerRecorder is a stand-in for a local model server: it records each
// request's headers and fails it with a non-retryable status.
type headerRecorder struct {
	seen []http.Header
	mu   sync.Mutex
}

func (h *headerRecorder) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.seen = append(h.seen, r.Header.Clone())
		h.mu.Unlock()
		http.Error(w, `{"error":{"message":"recorded"}}`, http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (h *headerRecorder) headers(t *testing.T) []http.Header {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.seen) == 0 {
		t.Fatal("the client never reached the base_url server")
	}
	return h.seen
}

func chatOnce(t *testing.T, settings config.LLMSettings) {
	t.Helper()
	c, err := NewLLMClient(settings)
	if err != nil {
		t.Fatalf("NewLLMClient: %v", err)
	}
	msgs := []message.Message{message.NewChatMessage(message.MessageTypeUser, "hi")}
	_, _ = c.Chat(context.Background(), msgs, false, nil) // the server always fails it
}

func assertNoLeak(t *testing.T, hs []http.Header, wantAuth string) {
	t.Helper()
	for _, h := range hs {
		for name, vals := range h {
			v := strings.Join(vals, ",")
			for _, secret := range []string{
				leakOpenAIKey, leakOpenAIAdmin, leakAnthropicKey, leakAnthropicAuth, leakCustomHeader,
				"org-real", "proj-real",
			} {
				if strings.Contains(v, secret) {
					t.Errorf("header %s leaked ambient credential %q", name, secret)
				}
			}
		}
		got := h.Get("Authorization") + h.Get("X-Api-Key")
		if !strings.Contains(got, wantAuth) || (wantAuth == "" && got != "") {
			t.Errorf("auth headers = %q, want %q", got, wantAuth)
		}
	}
}

func TestBaseURL_DoesNotLeakAmbientCredentials(t *testing.T) {
	for _, backend := range []string{"openai", "anthropic"} {
		t.Run(backend+"/no api_key_env sends no key", func(t *testing.T) {
			plantAmbientCredentials(t)
			var rec headerRecorder
			url := rec.start(t)
			chatOnce(t, config.LLMSettings{Backend: backend, Model: "local-model", BaseURL: url})
			assertNoLeak(t, rec.headers(t), "")
		})
		t.Run(backend+"/api_key_env sends that key", func(t *testing.T) {
			plantAmbientCredentials(t)
			t.Setenv(keyVar, "local-key")
			var rec headerRecorder
			url := rec.start(t)
			chatOnce(t, config.LLMSettings{
				Backend: backend, Model: "local-model", BaseURL: url, APIKeyEnv: keyVar,
			})
			assertNoLeak(t, rec.headers(t), "local-key")
		})
	}
}

func TestAPIKeyEnv_UnsetIsAnError(t *testing.T) {
	t.Setenv(keyVar, "")
	_, err := NewLLMClient(config.LLMSettings{
		Backend: "openai", BaseURL: "http://localhost:1/v1", APIKeyEnv: keyVar,
	})
	if err == nil || !strings.Contains(err.Error(), keyVar) {
		t.Fatalf("err = %v, want one naming LOCAL_LLM_API_KEY", err)
	}
}

func TestGeminiBaseURL_RequiresAPIKeyEnv(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "real-gemini-key")
	_, err := NewLLMClient(config.LLMSettings{Backend: "gemini", BaseURL: "http://localhost:1"})
	if err == nil || !strings.Contains(err.Error(), "api_key_env") {
		t.Fatalf("err = %v, want one asking for api_key_env", err)
	}
}
