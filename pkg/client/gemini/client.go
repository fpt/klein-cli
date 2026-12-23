package gemini

import (
	"context"
	"fmt"
	"iter"
	"os"

	"google.golang.org/genai"

	"github.com/fpt/klein-cli/pkg/agent/domain"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
	"github.com/fpt/klein-cli/pkg/message"
)

var geminiLogger = pkgLogger.NewComponentLogger("gemini-client")

// GeminiCore holds shared resources for Gemini clients
type GeminiCore struct {
	client    *genai.Client
	model     string
	maxTokens int
	effort    string // klein reasoning effort, sent as thinkingLevel
	// noImages is set for a model without image input (llm.vision = false).
	noImages bool
	// configuredWindow is llm.context_window, or 0 when unset.
	configuredWindow int

	// lastUsage is shared by all wrappers built from this core so token usage
	// reported via the original client stays accurate even when per-invocation
	// wrappers make the actual API calls.
	lastUsage message.TokenUsage
}

// GeminiClient implements ToolCallingLLM and VisionLLM interfaces
type GeminiClient struct {
	*GeminiCore
	toolManager domain.ToolManager

	// Caching/session hints
	sessionID string
	cacheOpts domain.ModelSideCacheOptions
}

// apiVersion is the Gemini API version to call. genai v1.78 moved the SDK
// default from v1beta to v1. Gemini 4 works on v1 too, but klein keeps v1beta
// as the conservative choice: it is what klein ran on before the upgrade and
// where Google's Gemini 4 examples point. GOOGLE_GENAI_API_VERSION still
// overrides it (an in-code APIVersion would otherwise take precedence).
func apiVersion() string {
	if os.Getenv("GOOGLE_GENAI_API_VERSION") != "" {
		return "" // let the SDK read the env var
	}
	return "v1beta"
}

// NewGeminiClient creates a new Gemini client with the specified model
func NewGeminiClient(model string) (*GeminiClient, error) {
	return NewGeminiClientWithTokens(model, 0, "", domain.LLMEndpoint{}) // 0 = use default
}

// NewGeminiClientWithTokens creates a new Gemini client with configurable
// maxTokens. ep overrides the API endpoint and picks the credential; the zero
// value is the Gemini API with $GEMINI_API_KEY.
func NewGeminiClientWithTokens(
	model string, maxTokens int, effort string, ep domain.LLMEndpoint,
) (*GeminiClient, error) {
	apiKey := ep.APIKey
	switch {
	case apiKey != "":
	case ep.Isolated:
		// genai falls back to GOOGLE_API_KEY / GEMINI_API_KEY when given no
		// key, which would hand a Google credential to the foreign server.
		return nil, fmt.Errorf("gemini with llm.base_url needs llm.api_key_env")
	default:
		apiKey = os.Getenv("GEMINI_API_KEY")
		if apiKey == "" {
			return nil, fmt.Errorf("GEMINI_API_KEY environment variable not set")
		}
	}

	ctx := context.Background()
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:  apiKey,
		Backend: genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{
			APIVersion: apiVersion(),
			BaseURL:    ep.BaseURL,
			// Retries are opt-in in the SDK: without RetryOptions a 503 or 429
			// is a single attempt that fails the whole run. The zero value takes
			// the SDK defaults (5 attempts, exponential backoff, retrying 408/
			// 429/500/502/503/504/529). This covers an error returned as the
			// HTTP status; one sent as an SSE event after a 200 is retried by
			// streamWithRetry.
			RetryOptions: &genai.HTTPRetryOptions{},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create Gemini client: %w", err)
	}

	// Validate and map model name
	geminiModel := getGeminiModel(model)

	// Use default maxTokens if not specified
	if maxTokens <= 0 {
		maxTokens = getModelCapabilities(geminiModel).MaxTokens
	}

	core := &GeminiCore{
		client:    client,
		model:     geminiModel,
		maxTokens: maxTokens,
		effort:    effort,
	}

	return &GeminiClient{
		GeminiCore: core,
	}, nil
}

// NewGeminiClientFromCore creates a new client instance from existing core (for factory pattern)
func NewGeminiClientFromCore(core *GeminiCore) *GeminiClient {
	return &GeminiClient{
		GeminiCore: core,
	}
}

// ModelIdentifier implementation
func (c *GeminiClient) ModelID() string { return c.model }

// ContextWindowProvider implementation
func (c *GeminiClient) MaxContextTokens() int {
	if c.configuredWindow > 0 {
		return c.configuredWindow
	}
	caps := getModelCapabilities(c.model)
	if caps.MaxContextWindow > 0 {
		return caps.MaxContextWindow
	}
	// Conservative default for Gemini 2.5 family
	return 1048576
}

// TokenUsageProvider implementation
func (c *GeminiClient) LastTokenUsage() (message.TokenUsage, bool) {
	if c.lastUsage.InputTokens != 0 || c.lastUsage.OutputTokens != 0 || c.lastUsage.TotalTokens != 0 {
		return c.lastUsage, true
	}
	return message.TokenUsage{}, false
}

// SessionAware implementation
func (c *GeminiClient) SetSessionID(id string) { c.sessionID = id }
func (c *GeminiClient) SessionID() string      { return c.sessionID }

// ModelSideCacheConfigurator implementation (store hints for later use)
func (c *GeminiClient) ConfigureModelSideCache(opts domain.ModelSideCacheOptions) { c.cacheOpts = opts }

// Chat implements the basic LLM interface with thinking control
func (c *GeminiClient) Chat(ctx context.Context, messages []message.Message, enableThinking bool, thinkingChan chan<- string) (message.Message, error) {
	c.lastUsage = message.TokenUsage{}
	if c.noImages {
		messages = message.WithoutImages(messages)
	}
	// Convert internal messages to Gemini format
	geminiContents := make([]*genai.Content, 0)
	var systemInstruction *genai.Content

	for _, msg := range messages {
		switch msg.Type() {
		case message.MessageTypeUser:
			// Handle images if present
			if images := msg.Images(); len(images) > 0 {
				// Create parts with both text and images
				parts := []*genai.Part{}
				if content := msg.Content(); content != "" {
					parts = append(parts, &genai.Part{Text: content})
				}
				// TODO: Implement image handling with proper base64 decoding
				// For now, just add text content
				geminiContents = append(geminiContents, genai.NewContentFromParts(parts, genai.RoleUser))
			} else {
				geminiContents = append(geminiContents, genai.NewContentFromText(msg.Content(), genai.RoleUser))
			}

		case message.MessageTypeAssistant:
			// Add assistant messages as context
			geminiContents = append(geminiContents, genai.NewContentFromText(msg.Content(), genai.RoleModel))

		case message.MessageTypeSystem:
			// Use the last system message as system instruction
			systemInstruction = genai.NewContentFromText(msg.Content(), genai.RoleUser)

			// Skip tool call and result messages for basic chat
		}
	}

	// Prepare configuration with thinking support
	config := &genai.GenerateContentConfig{
		MaxOutputTokens: int32(c.maxTokens),
	}
	if systemInstruction != nil {
		config.SystemInstruction = systemInstruction
	}

	config.ThinkingConfig = c.thinkingConfig(false)

	// Enable thinking if requested and model supports it
	if enableThinking && c.isThinkingCapable() {
		config.ThinkingConfig = c.thinkingConfig(true)

		// Use streaming for progressive thinking display (no tool handling in basic chat)
		return c.chatWithStreaming(ctx, geminiContents, config, true, false, enableThinking, thinkingChan)
	}

	// Generate content using the Models interface (non-streaming)
	resp, err := c.client.Models.GenerateContent(ctx, c.model, geminiContents, config)
	if err != nil {
		return nil, fmt.Errorf("Gemini API call failed: %w", err)
	}

	c.recordUsage(resp.UsageMetadata)

	if len(resp.Candidates) == 0 {
		return nil, fmt.Errorf("no response from Gemini")
	}

	// Extract text content from response
	responseText := resp.Text()
	if responseText == "" {
		return nil, c.emptyResponseError(resp.Candidates[0].FinishReason)
	}
	c.warnIfTruncated(resp.Candidates[0].FinishReason)

	return message.NewChatMessage(message.MessageTypeAssistant, responseText), nil
}

// thinkingConfig returns the thinking settings for a request: the thinking
// level from effort, and whether thought summaries are returned. nil when
// there is nothing to set.
func (c *GeminiCore) thinkingConfig(includeThoughts bool) *genai.ThinkingConfig {
	level := thinkingLevelFor(c.model, c.effort)
	if !includeThoughts && level == "" {
		return nil
	}
	return &genai.ThinkingConfig{IncludeThoughts: includeThoughts, ThinkingLevel: level}
}

// isThinkingCapable checks if the current model supports thinking
func (c *GeminiClient) isThinkingCapable() bool {
	capabilities := getModelCapabilities(c.model)
	return capabilities.IsReasoningModel
}

// chatWithStreaming handles streaming generation with progressive thinking display
// The handleTools parameter controls whether to process function calls or treat them as regular text
func (c *GeminiClient) chatWithStreaming(ctx context.Context, contents []*genai.Content, config *genai.GenerateContentConfig, showThinking bool, handleTools bool, enableThinking bool, thinkingChan chan<- string) (message.Message, error) {
	if !(showThinking && enableThinking) {
		thinkingChan = nil // thinking is collected but not shown
	}
	open := func() iter.Seq2[*genai.GenerateContentResponse, error] {
		return c.client.Models.GenerateContentStream(ctx, c.model, contents, config)
	}
	res, err := streamWithRetry(ctx, open, handleTools, thinkingChan)

	// Signal end of thinking if any was shown
	if res != nil && res.emitted && thinkingChan != nil {
		message.EndThinking(thinkingChan)
	}
	if err != nil {
		return nil, fmt.Errorf("Gemini streaming error: %w", err)
	}

	c.recordUsage(res.usage)

	// Check if we have tool calls to return (only when tool handling is enabled)
	if len(res.toolCallParts) > 0 {
		c.warnIfTruncated(res.finishReason)
		return toolCallsFromParts(res.toolCallParts), nil
	}

	finalText := res.text.String()
	if finalText == "" {
		return nil, c.emptyResponseError(res.finishReason)
	}
	c.warnIfTruncated(res.finishReason)

	// If we have thinking content, create message with thinking
	if res.thinking.Len() > 0 {
		return message.NewChatMessageWithThinking(
			message.MessageTypeAssistant,
			finalText,
			res.thinking.String(),
		), nil
	}

	return message.NewChatMessage(message.MessageTypeAssistant, finalText), nil
}

// SetToolManager implements ToolCallingLLM interface
func (c *GeminiClient) SetToolManager(toolManager domain.ToolManager) {
	c.toolManager = toolManager
}

// GetToolManager implements ToolCallingLLM interface
func (c *GeminiClient) GetToolManager() domain.ToolManager {
	return c.toolManager
}

// IsToolCapable checks if the Gemini client supports native tool calling
func (c *GeminiClient) IsToolCapable() bool {
	return getModelCapabilities(c.model).SupportsToolCalling
}

// ChatWithToolChoice implements ToolCallingLLM interface with tool manager integration
func (c *GeminiClient) ChatWithToolChoice(ctx context.Context, messages []message.Message, toolChoice domain.ToolChoice, enableThinking bool, thinkingChan chan<- string) (message.Message, error) {
	c.lastUsage = message.TokenUsage{}
	if c.noImages {
		messages = message.WithoutImages(messages)
	}
	geminiContents, systemInstruction := convertMessagesToGemini(messages)

	// Prepare configuration
	config := &genai.GenerateContentConfig{
		MaxOutputTokens: int32(c.maxTokens),
	}
	if systemInstruction != nil {
		config.SystemInstruction = systemInstruction
	}

	// Add tools from tool manager if available
	if c.toolManager != nil {
		tools := convertToolsToGemini(c.toolManager.GetTools())
		if len(tools) > 0 {
			// Add tools to config
			config.Tools = tools

			// Set native tool choice using ToolConfig and FunctionCallingConfig
			toolConfig := convertToolChoiceToGemini(toolChoice, tools)
			if toolConfig != nil {
				config.ToolConfig = toolConfig
			}
		}
	}

	// Enable thinking for tool calling as well
	if c.isThinkingCapable() {
		config.ThinkingConfig = c.thinkingConfig(true)

		// Use streaming for progressive thinking display with tool handling enabled
		return c.chatWithStreaming(ctx, geminiContents, config, true, true, enableThinking, thinkingChan)
	}

	// Generate content using the Models interface (non-streaming)
	resp, err := c.client.Models.GenerateContent(ctx, c.model, geminiContents, config)
	if err != nil {
		return nil, fmt.Errorf("Gemini API call failed: %w", err)
	}

	c.recordUsage(resp.UsageMetadata)

	if len(resp.Candidates) == 0 {
		return nil, fmt.Errorf("no response from Gemini")
	}

	// Check if response contains function calls (collect all)
	if resp.Candidates[0].Content != nil {
		if calls := toolCallsFromParts(resp.Candidates[0].Content.Parts); calls != nil {
			return calls, nil
		}
	}

	// Extract text content from response
	responseText := resp.Text()
	if responseText == "" {
		return nil, c.emptyResponseError(resp.Candidates[0].FinishReason)
	}
	c.warnIfTruncated(resp.Candidates[0].FinishReason)

	return message.NewChatMessage(message.MessageTypeAssistant, responseText), nil
}

// SupportsVision implements VisionLLM interface
func (c *GeminiClient) SupportsVision() bool {
	return !c.noImages && getModelCapabilities(c.model).SupportsVision
}

// DisableImageInput marks the model as text-only (llm.vision = false).
func (c *GeminiCore) DisableImageInput() { c.noImages = true }

// SetContextWindow sets the model's context size (llm.context_window).
func (c *GeminiCore) SetContextWindow(tokens int) { c.configuredWindow = tokens }

// ConfiguredContextTokens implements domain.ConfiguredContextWindow.
func (c *GeminiCore) ConfiguredContextTokens() int { return c.configuredWindow }
