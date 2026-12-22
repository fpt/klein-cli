package domain

// LLMEndpoint says where a direct LLM client sends requests and which
// credential it may send there.
type LLMEndpoint struct {
	// BaseURL overrides the provider's API endpoint. Empty keeps the SDK
	// default (which may itself come from the provider's *_BASE_URL variable).
	BaseURL string
	// APIKey is the credential to send. Empty means: read the provider's own
	// key variable (OPENAI_API_KEY, ...) unless Isolated, in which case send none.
	APIKey string
	// Isolated cuts the client off from the SDK's ambient configuration — the
	// provider's key variables, org/project ids, custom headers — so that a
	// credential meant for the provider never reaches a server it does not
	// own. Set whenever BaseURL comes from klein's settings.
	Isolated bool
}
