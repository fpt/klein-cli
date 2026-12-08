package gemini

import (
	"strings"

	"google.golang.org/genai"
)

// Google Gemini Models
// https://ai.google.dev/gemini-api/docs/models
//
// klein targets the Gemini 4 generation:
//   - gemini-4-carbon   — most capable reasoning model (default)
//   - gemini-4-neon     — frontier-level, fast end-to-end task completion
//   - gemini-4-hydrogen — frontier-level, fast dependable execution
//   - gemini-4-argon    — superseded by carbon (Google's docs announce routing
//     to carbon from 2026-12-15; models.get does not yet mark it deprecated)
//
// Thinking depth is set with thinkingLevel, not a token budget. Carbon and
// Argon accept LOW/MEDIUM/HIGH; Neon and Hydrogen add XHIGH. MINIMAL is
// rejected by all of them.

const (
	modelGemini4Carbon   = "gemini-4-carbon"
	modelGemini4Argon    = "gemini-4-argon"
	modelGemini4Neon     = "gemini-4-neon"
	modelGemini4Hydrogen = "gemini-4-hydrogen"

	modelGeminiDefault = modelGemini4Carbon
)

// getGeminiModel returns the model to request: the default when unset, a
// bare Gemini 4 name ("carbon", "argon", "neon", "hydrogen") resolved to its
// full id, and any other name passed through unchanged so an invalid name
// surfaces as an API error rather than being silently swapped.
func getGeminiModel(model string) string {
	switch model {
	case "":
		return modelGeminiDefault
	case "carbon":
		return modelGemini4Carbon
	case "argon":
		return modelGemini4Argon
	case "neon":
		return modelGemini4Neon
	case "hydrogen":
		return modelGemini4Hydrogen
	default:
		return model
	}
}

// supportsXHigh reports whether the model accepts the XHIGH thinking level.
func supportsXHigh(model string) bool {
	return strings.HasPrefix(model, modelGemini4Neon) || strings.HasPrefix(model, modelGemini4Hydrogen)
}

// thinkingLevelFor maps klein's effort onto a Gemini thinking level. The
// lowest level is LOW, so none/minimal land there; xhigh/max land on XHIGH
// where the model has it and HIGH otherwise. Empty leaves the API default.
func thinkingLevelFor(model, effort string) genai.ThinkingLevel {
	switch effort {
	case "":
		return ""
	case "none", "minimal", "low":
		return genai.ThinkingLevelLow
	case "medium":
		return genai.ThinkingLevelMedium
	case "high":
		return genai.ThinkingLevelHigh
	default:
		if supportsXHigh(model) {
			return genai.ThinkingLevelXhigh
		}
		return genai.ThinkingLevelHigh
	}
}

// ModelCapabilities represents the capabilities of a Gemini model
type ModelCapabilities struct {
	SupportsVision      bool
	SupportsToolCalling bool
	SupportsStructured  bool
	MaxTokens           int
	// MaxContextWindow is the approximate input context window size
	// Gemini 4 models support ~1,048,576 token input contexts.
	MaxContextWindow     int
	SupportsSystemPrompt bool
	SupportsMultimodal   bool
	IsReasoningModel     bool
}

// getModelCapabilities returns the capability profile for a model. Every
// model is treated as the Gemini 4 generation; only the output cap differs.
// Thinking and output share max_output_tokens, so the cap is the model's
// outputTokenLimit from models.get: 65,536 for neon/hydrogen, 32,768 for
// carbon/argon (and for any name klein does not know, as the conservative
// choice). The API does not reject a larger maxOutputTokens, so a request
// succeeding above these values is not evidence the model can emit more.
func getModelCapabilities(model string) ModelCapabilities {
	maxTokens := 32768
	switch {
	case strings.HasPrefix(model, modelGemini4Neon),
		strings.HasPrefix(model, modelGemini4Hydrogen):
		maxTokens = 65536
	}
	return ModelCapabilities{
		SupportsVision:       true,
		SupportsToolCalling:  true, // Function calling; requires thought signatures echoed back
		SupportsStructured:   true, // Structured output supported
		MaxTokens:            maxTokens,
		MaxContextWindow:     1048576, // Input limit: 1,048,576
		SupportsSystemPrompt: true,
		SupportsMultimodal:   true, // Text, images, video, audio, PDF
		IsReasoningModel:     true, // Thinking supported via thinkingLevel
	}
}
