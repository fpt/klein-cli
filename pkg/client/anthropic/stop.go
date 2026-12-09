package anthropic

import (
	"fmt"

	"github.com/anthropics/anthropic-sdk-go"

	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
)

var anthropicLogger = pkgLogger.NewComponentLogger("anthropic-client")

// checkStopReason turns a stop reason that makes the response unusable into an
// error that says so, instead of the "no content" or JSON-parse failure it
// would otherwise surface as. A response that was cut short but still holds a
// usable answer is returned with a warning.
func (c *AnthropicCore) checkStopReason(acc *anthropic.Message, text string, toolCalls int) error {
	switch acc.StopReason {
	case anthropic.StopReasonRefusal:
		msg := "Claude declined to respond (stop reason: refusal)"
		if d := acc.StopDetails; d.JSON.Category.Valid() || d.Explanation != "" {
			msg = fmt.Sprintf("Claude declined to respond (refusal, category %s): %s", d.Category, d.Explanation)
		}
		return fmt.Errorf("%s", msg)

	case anthropic.StopReasonMaxTokens, anthropic.StopReasonModelContextWindowExceeded:
		limit := fmt.Sprintf("the output token limit (max_tokens %d)", c.maxTokens)
		if acc.StopReason == anthropic.StopReasonModelContextWindowExceeded {
			limit = "the model's context window"
		}
		// A tool call cut off mid-arguments cannot be run: its input is
		// incomplete JSON, or worse, complete JSON missing later fields.
		if toolCalls > 0 {
			return fmt.Errorf("Claude's response reached %s while writing a tool call, so its arguments are incomplete (stop reason: %s)", limit, acc.StopReason)
		}
		if text == "" {
			return fmt.Errorf("Claude's response reached %s before producing an answer; thinking shares that limit (stop reason: %s)", limit, acc.StopReason)
		}
		anthropicLogger.Warn("Claude's response was cut off and may be incomplete", "stop_reason", acc.StopReason, "max_tokens", c.maxTokens)
		return nil
	}

	// A response of thinking alone (no text, no tool call) is passed on as an
	// empty answer, as before; only one with no blocks at all is an error.
	if len(acc.Content) == 0 {
		if acc.StopReason != "" {
			return fmt.Errorf("no content in Anthropic response (stop reason: %s)", acc.StopReason)
		}
		return fmt.Errorf("no content in accumulated Anthropic message")
	}
	return nil
}
