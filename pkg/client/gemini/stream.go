package gemini

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"time"

	"google.golang.org/genai"

	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
	"github.com/fpt/klein-cli/pkg/message"
)

// streamAttempts is how many times a stream is opened when it fails with a
// retryable error before anything has been shown to the user. The SDK's own
// HTTP retries come first, so this only adds attempts for an error that
// arrives inside a stream that started with a 200.
const streamAttempts = 3

// streamRetryDelay is the wait before retry n (1-based). A variable so tests
// need not sleep.
var streamRetryDelay = func(n int) time.Duration {
	return time.Duration(1<<(n-1)) * time.Second // 1s, 2s, ...
}

// streamResult is what one pass over a response stream collected.
type streamResult struct {
	text          strings.Builder
	thinking      strings.Builder
	toolCallParts []*genai.Part
	usage         *genai.GenerateContentResponseUsageMetadata
	finishReason  genai.FinishReason
	// emitted is set once anything has been sent to the thinking channel.
	// After that a retry would show the user a second, different answer, so
	// the error is returned instead.
	emitted bool
}

// collectStream reads a response stream to the end, or to its first error.
// Function calls are collected only when handleTools is set; thought summaries
// go to thinkingChan when it is non-nil and are always kept in res.thinking.
func collectStream(stream iter.Seq2[*genai.GenerateContentResponse, error], handleTools bool, thinkingChan chan<- string) (*streamResult, error) {
	res := &streamResult{}
	for resp, err := range stream {
		if err != nil {
			return res, err
		}
		if resp == nil {
			continue
		}
		// Each chunk carries the usage so far; the last one carries the
		// total for the call (summed across automatic-continuation hops).
		if resp.UsageMetadata != nil {
			res.usage = resp.UsageMetadata
		}
		if len(resp.Candidates) == 0 || resp.Candidates[0] == nil {
			continue
		}
		cand := resp.Candidates[0]
		if cand.FinishReason != "" {
			res.finishReason = cand.FinishReason
		}
		if cand.Content == nil {
			continue
		}
		for _, part := range cand.Content.Parts {
			if handleTools && part.FunctionCall != nil {
				// Collect tool calls (with their thought signatures) for later processing
				res.toolCallParts = append(res.toolCallParts, part)
				continue
			}
			if part.Text == "" {
				continue
			}
			// Thought summaries are thinking, not part of the answer
			if part.Thought {
				if thinkingChan != nil {
					message.SendThinkingContent(thinkingChan, part.Text)
					res.emitted = true
				}
				res.thinking.WriteString(part.Text)
				continue
			}
			res.text.WriteString(part.Text)
		}
	}
	return res, nil
}

// streamWithRetry opens and collects a stream, reopening it when it fails with
// a retryable API error before anything was shown to the user. The SDK retries
// an error returned as the HTTP status, but not one sent as an error event
// inside a stream that began with a 200 — that is the case this covers.
func streamWithRetry(ctx context.Context, open func() iter.Seq2[*genai.GenerateContentResponse, error], handleTools bool, thinkingChan chan<- string) (*streamResult, error) {
	for attempt := 1; ; attempt++ {
		res, err := collectStream(open(), handleTools, thinkingChan)
		if err == nil {
			return res, nil
		}
		if res.emitted || attempt >= streamAttempts || !isRetryableAPIError(err) || ctx.Err() != nil {
			return res, err
		}
		delay := streamRetryDelay(attempt)
		geminiLogger.Warn("Gemini stream failed with a retryable error; retrying",
			"attempt", attempt, "of", streamAttempts, "delay", delay, "error", err)
		select {
		case <-ctx.Done():
			return res, err
		case <-time.After(delay):
		}
	}
}

// retryableCodes are the HTTP codes the SDK itself retries by default.
var retryableCodes = map[int]bool{408: true, 429: true, 500: true, 502: true, 503: true, 504: true, 529: true}

// isRetryableAPIError reports whether err is a Gemini API error with a
// transient status (overloaded, rate-limited, unavailable, …).
func isRetryableAPIError(err error) bool {
	if apiErr, ok := errors.AsType[genai.APIError](err); ok {
		return retryableCodes[apiErr.Code]
	}
	if apiErr, ok := errors.AsType[*genai.APIError](err); ok && apiErr != nil {
		return retryableCodes[apiErr.Code]
	}
	return false
}

// usageFromMetadata converts Gemini usage into klein's. Output counts thought
// tokens too, as the Anthropic and OpenAI clients do: they are billed as
// output, and a token budget that ignored them would undercount a thinking
// model badly.
func usageFromMetadata(u *genai.GenerateContentResponseUsageMetadata) message.TokenUsage {
	return message.TokenUsage{
		InputTokens:  int(u.PromptTokenCount),
		OutputTokens: int(u.CandidatesTokenCount + u.ThoughtsTokenCount),
		TotalTokens:  int(u.TotalTokenCount),
		CachedTokens: int(u.CachedContentTokenCount),
	}
}

// recordUsage stores a call's token usage for LastTokenUsage and logs it.
// A nil u (the response carried none) leaves the usage empty.
func (c *GeminiCore) recordUsage(u *genai.GenerateContentResponseUsageMetadata) {
	if u == nil {
		return
	}
	c.lastUsage = usageFromMetadata(u)

	geminiLogger.DebugWithIntention(pkgLogger.IntentionStatistics, "Gemini API Usage",
		"input_tokens", c.lastUsage.InputTokens, "output_tokens", c.lastUsage.OutputTokens,
		"thoughts_tokens", u.ThoughtsTokenCount, "cached_tokens", c.lastUsage.CachedTokens,
		"total_tokens", c.lastUsage.TotalTokens, "model", c.model)
	if c.maxTokens <= 0 {
		return
	}
	utilizationPct := float64(c.lastUsage.OutputTokens) / float64(c.maxTokens) * 100
	geminiLogger.DebugWithIntention(pkgLogger.IntentionStatistics, "Token utilization",
		"percent", fmt.Sprintf("%.1f", utilizationPct), "output", c.lastUsage.OutputTokens, "max_output", c.maxTokens)
	if utilizationPct > 90 {
		geminiLogger.Warn("Very high token usage - potential truncation risk!", "percent", fmt.Sprintf("%.1f", utilizationPct))
	} else if utilizationPct > 80 {
		geminiLogger.Warn("High token usage - approaching limit", "percent", fmt.Sprintf("%.1f", utilizationPct))
	}
}

// emptyResponseError explains a response with neither text nor tool calls,
// using the finish reason where it says more than "empty".
func (c *GeminiCore) emptyResponseError(reason genai.FinishReason) error {
	switch reason {
	case genai.FinishReasonMaxTokens:
		return fmt.Errorf("Gemini stopped at the output token limit (%d) before answering: thinking shares that limit and used it up (finish reason %s)", c.maxTokens, reason)
	case genai.FinishReasonMalformedFunctionCall:
		return fmt.Errorf("Gemini produced a malformed function call (finish reason %s)", reason)
	case "", genai.FinishReasonStop, genai.FinishReasonUnspecified:
		return fmt.Errorf("empty response from Gemini")
	default:
		return fmt.Errorf("empty response from Gemini (finish reason %s)", reason)
	}
}

// warnIfTruncated logs when a response that did produce output was cut off at
// the output token limit, so the answer (or a tool call's arguments) may be
// incomplete.
func (c *GeminiCore) warnIfTruncated(reason genai.FinishReason) {
	if reason == genai.FinishReasonMaxTokens {
		geminiLogger.Warn("Gemini response hit the output token limit and may be truncated", "max_tokens", c.maxTokens, "model", c.model)
	}
}
