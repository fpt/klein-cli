package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/message"
)

const localModel = "local-model"

// tinyPNG is a 1x1 PNG, base64 (the form klein keeps images in).
const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

// bodyRecorder stands in for a model server: it records each request body and
// fails the request with a 400 carrying errMsg.
type bodyRecorder struct {
	errMsg string
	bodies []string
	mu     sync.Mutex
}

func (b *bodyRecorder) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.bodies = append(b.bodies, string(data))
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"`+b.errMsg+`","type":"invalid_request_error"}}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// screenshotTurn is a conversation whose last tool result carries an image,
// as modeler__screenshot's does.
func screenshotTurn() []message.Message {
	call := message.NewToolCallMessage("screenshot", message.ToolArgumentValues{"view": "front"})
	result := message.NewToolResultMessageWithImages(call.ID(), `{"view":"front"}`, []string{tinyPNG}, "")
	return []message.Message{message.NewChatMessage(message.MessageTypeUser, "look at it"), call, result}
}

func TestVisionFalse_SendsNoImages(t *testing.T) {
	t.Parallel()
	off := false
	for _, backend := range []string{config.DefaultBackend, "anthropic"} {
		for _, vision := range []*bool{nil, &off} {
			name := backend + "/vision=default"
			if vision != nil {
				name = backend + "/vision=false"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				checkVisionCase(t, backend, vision)
			})
		}
	}
}

func checkVisionCase(t *testing.T, backend string, vision *bool) {
	t.Helper()
	rec := bodyRecorder{errMsg: "recorded"}
	url := rec.start(t)
	c, err := NewLLMClient(config.LLMSettings{Backend: backend, Model: localModel, BaseURL: url, Vision: vision})
	if err != nil {
		t.Fatalf("NewLLMClient: %v", err)
	}
	_, _ = c.Chat(context.Background(), screenshotTurn(), false, nil)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.bodies) == 0 {
		t.Fatal("no request reached the server")
	}
	body := rec.bodies[0]
	wantImage := vision == nil
	if sent := strings.Contains(body, tinyPNG); sent != wantImage {
		t.Errorf("image sent = %v, want %v", sent, wantImage)
	}
	if !wantImage && !strings.Contains(body, "image(s) omitted") {
		t.Error("vision=false: the model was not told an image was omitted")
	}
	if v, ok := c.(domain.VisionLLM); ok && v.SupportsVision() != wantImage {
		t.Errorf("SupportsVision() = %v, want %v", v.SupportsVision(), wantImage)
	}
}

func TestOpenAIError_IncludesServerMessage(t *testing.T) {
	t.Parallel()
	const reason = "this server was started without the vision encoder, so it cannot read images"
	rec := bodyRecorder{errMsg: reason}
	url := rec.start(t)
	c, err := NewLLMClient(config.LLMSettings{Backend: config.DefaultBackend, Model: localModel, BaseURL: url})
	if err != nil {
		t.Fatalf("NewLLMClient: %v", err)
	}
	_, err = c.Chat(context.Background(), screenshotTurn(), false, nil)
	if err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("err = %v, want it to carry the server's message", err)
	}
	if !strings.Contains(err.Error(), "400") {
		t.Errorf("err = %v, want the status kept too", err)
	}
}
