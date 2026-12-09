package gemini

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"
	"time"

	"google.golang.org/genai"
)

func init() { streamRetryDelay = func(int) time.Duration { return 0 } }

type chunk struct {
	resp *genai.GenerateContentResponse
	err  error
}

func seqOf(chunks ...chunk) iter.Seq2[*genai.GenerateContentResponse, error] {
	return func(yield func(*genai.GenerateContentResponse, error) bool) {
		for _, c := range chunks {
			if !yield(c.resp, c.err) {
				return
			}
		}
	}
}

func textChunk(text string, thought bool) chunk {
	return chunk{resp: &genai.GenerateContentResponse{Candidates: []*genai.Candidate{{
		Content: &genai.Content{Parts: []*genai.Part{{Text: text, Thought: thought}}},
	}}}}
}

var unavailable = genai.APIError{Code: 503, Status: "UNAVAILABLE", Message: "The service is currently unavailable."}

// The last chunk's usage is the call's total, and it is what gets recorded —
// including cached and thought tokens.
func TestCollectStreamRecordsUsageAndFinishReason(t *testing.T) {
	t.Parallel()
	last := chunk{resp: &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{{FinishReason: genai.FinishReasonStop}},
		UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
			PromptTokenCount: 100, CandidatesTokenCount: 20, ThoughtsTokenCount: 30,
			CachedContentTokenCount: 60, TotalTokenCount: 150,
		},
	}}
	first := textChunk("hello", false)
	first.resp.UsageMetadata = &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 100, TotalTokenCount: 101}

	res, err := collectStream(seqOf(first, last), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.text.String() != "hello" || res.finishReason != genai.FinishReasonStop {
		t.Fatalf("text %q reason %q", res.text.String(), res.finishReason)
	}

	core := &GeminiCore{maxTokens: 1000}
	core.recordUsage(res.usage)
	got := core.lastUsage
	if got.InputTokens != 100 || got.OutputTokens != 50 || got.TotalTokens != 150 || got.CachedTokens != 60 {
		t.Errorf("usage = %+v", got)
	}
}

// A 503 inside the stream before anything was shown is retried; the retry's
// answer is the only one returned.
func TestStreamWithRetryRetriesTransientError(t *testing.T) {
	t.Parallel()
	calls := 0
	open := func() iter.Seq2[*genai.GenerateContentResponse, error] {
		calls++
		if calls == 1 {
			return seqOf(textChunk("partial", false), chunk{err: unavailable})
		}
		return seqOf(textChunk("ok", false))
	}
	res, err := streamWithRetry(context.Background(), open, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || res.text.String() != "ok" {
		t.Errorf("calls %d text %q", calls, res.text.String())
	}
}

func TestStreamWithRetryGivesUp(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		open      func() iter.Seq2[*genai.GenerateContentResponse, error]
		thinking  bool
		wantCalls int
	}{
		"persistent 503": {open: func() iter.Seq2[*genai.GenerateContentResponse, error] {
			return seqOf(chunk{err: unavailable})
		}, wantCalls: streamAttempts},
		"not retryable": {open: func() iter.Seq2[*genai.GenerateContentResponse, error] {
			return seqOf(chunk{err: genai.APIError{Code: 400, Message: "bad request"}})
		}, wantCalls: 1},
		"plain error": {open: func() iter.Seq2[*genai.GenerateContentResponse, error] {
			return seqOf(chunk{err: errors.New("boom")})
		}, wantCalls: 1},
		// Thinking already reached the user: a retry would show a second answer.
		"after thinking shown": {open: func() iter.Seq2[*genai.GenerateContentResponse, error] {
			return seqOf(textChunk("hmm", true), chunk{err: unavailable})
		}, thinking: true, wantCalls: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			open := func() iter.Seq2[*genai.GenerateContentResponse, error] { calls++; return tc.open() }
			var ch chan string
			if tc.thinking {
				ch = make(chan string, 16)
			}
			_, err := streamWithRetry(context.Background(), open, true, ch)
			if err == nil {
				t.Fatal("expected an error")
			}
			if calls != tc.wantCalls {
				t.Errorf("calls = %d, want %d", calls, tc.wantCalls)
			}
		})
	}
}

func TestEmptyResponseErrorNamesFinishReason(t *testing.T) {
	t.Parallel()
	c := &GeminiCore{maxTokens: 8192}
	if err := c.emptyResponseError(genai.FinishReasonMaxTokens); !strings.Contains(err.Error(), "token limit") || !strings.Contains(err.Error(), "8192") {
		t.Errorf("MAX_TOKENS: %v", err)
	}
	if err := c.emptyResponseError(genai.FinishReasonMalformedFunctionCall); !strings.Contains(err.Error(), "malformed function call") {
		t.Errorf("MALFORMED_FUNCTION_CALL: %v", err)
	}
	if err := c.emptyResponseError(genai.FinishReasonStop); err.Error() != "empty response from Gemini" {
		t.Errorf("STOP: %v", err)
	}
}
