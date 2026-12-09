package openai

import (
	"slices"
	"strings"

	"github.com/openai/openai-go/v3/shared"

	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
)

var logger = pkgLogger.NewComponentLogger("openai-client")

// The OpenAI models klein adopts (the gpt-6 line).
const (
	ModelAstra   = shared.ChatModelGPT6Astra
	ModelLuna    = shared.ChatModelGPT6Luna
	ModelSol     = shared.ChatModelGPT6Sol
	ModelSol61   = shared.ChatModelGPT6_1Sol
	ModelTerra61 = shared.ChatModelGPT6_1Terra
	ModelAstra62 = shared.ChatModelGPT6_2Astra
	ModelSol62   = shared.ChatModelGPT6_2Sol
)

// SupportedModels lists every OpenAI model klein adopts.
var SupportedModels = []string{ModelAstra, ModelLuna, ModelSol, ModelSol61, ModelTerra61, ModelAstra62, ModelSol62}

// defaultModel is used when no model name is supplied.
const defaultModel = ModelLuna

// getOpenAIModel maps a user-supplied model name to the model actually used.
// An empty name selects the default. Any other name is used as given, even one
// klein does not list: swapping it for the default would run a different model
// than the one asked for without saying so, while passing it through lets the
// API report an unknown name as an error. (The Gemini client does the same.)
func getOpenAIModel(model string) string {
	if model == "" {
		return defaultModel
	}
	if !isValidOpenAIModel(model) {
		logger.Warn("OpenAI model is not one klein lists; passing it through unchanged", "model", model)
	}
	return model
}

// isValidOpenAIModel reports whether model is one klein adopts: one of
// SupportedModels, or a dated variant of one (e.g. "gpt-6-luna-2026-09-01").
func isValidOpenAIModel(model string) bool {
	if slices.Contains(SupportedModels, model) {
		return true
	}
	return slices.ContainsFunc(SupportedModels, func(m string) bool {
		return strings.HasPrefix(model, m+"-")
	})
}

// modelsWithNoneEffort accept reasoning effort "none" (probed against the API,
// 2026-12-09; astra, 6.1-sol, 6.2-astra and 6.2-sol reject it). It is an
// allowlist rather than a denylist so that a model not probed — any name
// passed through unlisted — gets "none" raised to "low", which every gpt-6
// model accepts, instead of a request the API may reject. No listed model
// accepts "minimal"; every one accepts low through max.
var modelsWithNoneEffort = []string{ModelLuna, ModelSol, ModelTerra61}

// supportedEffort clamps effort to a level model accepts, moving up rather
// than failing the request: minimal becomes none, and none becomes low where
// the model is not known to have a none level.
func supportedEffort(model string, effort shared.ReasoningEffort) shared.ReasoningEffort {
	if effort == shared.ReasoningEffortMinimal {
		effort = shared.ReasoningEffortNone
	}
	hasNone := slices.ContainsFunc(modelsWithNoneEffort, func(m string) bool {
		// A dated variant ("gpt-6-sol-2026-…") shares its base model's levels.
		// gpt-6.1-sol does not start with "gpt-6-sol-", so the prefix match
		// cannot confuse versions.
		return model == m || strings.HasPrefix(model, m+"-")
	})
	if effort == shared.ReasoningEffortNone && !hasNone {
		effort = shared.ReasoningEffortLow
	}
	return effort
}

// ModelCapabilities describes the feature set of an OpenAI model.
type ModelCapabilities struct {
	SupportsVision      bool
	SupportsToolCalling bool
	SupportsStructured  bool
	// SupportsThinking indicates reasoning_effort is supported.
	SupportsThinking bool
	// MaxTokens is the default max output tokens for a single generation.
	MaxTokens int
	// MaxContextWindow is the approximate prompt-capacity context window.
	MaxContextWindow     int
	SupportsSystemPrompt bool
}

// capGPT6 is the capability profile shared by the adopted gpt-6 models.
var capGPT6 = ModelCapabilities{
	SupportsVision:       true,
	SupportsToolCalling:  true,
	SupportsStructured:   true,
	SupportsThinking:     true,
	MaxTokens:            32768,
	MaxContextWindow:     128000,
	SupportsSystemPrompt: true,
}

// getModelCapabilities returns the capability profile for a model. All adopted
// models share one profile (they are the same generation); an unlisted name
// passed through by getOpenAIModel is assumed to be a gpt-6 model as well.
func getModelCapabilities(_ string) ModelCapabilities {
	return capGPT6
}
