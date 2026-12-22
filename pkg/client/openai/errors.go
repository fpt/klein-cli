package openai

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/openai/openai-go/v3"
)

// maxServerMessage caps how much of a server's error message klein repeats.
const maxServerMessage = 500

// withServerMessage appends the server's own explanation to an API error.
// openai-go's Error() deliberately prints only the status ("400 Bad Request"),
// because request URLs and some fields can carry secrets; the error body's
// message field is the server's human-readable reason, which is what a user
// needs to act on (e.g. a local server saying it cannot read images).
func withServerMessage(err error) error {
	var apiErr *openai.Error
	if !errors.As(err, &apiErr) || apiErr.Message == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, truncate(apiErr.Message, maxServerMessage))
}

// truncate caps s at max bytes, cutting on a rune boundary so the result
// stays valid UTF-8 (server messages may be in any language).
func truncate(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
