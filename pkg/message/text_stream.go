package message

import "context"

type textStreamKey struct{}

// WithTextStream returns a context whose model call reports its answer's text to
// sink as it is generated. Clients without streaming ignore it.
func WithTextStream(ctx context.Context, sink func(text string)) context.Context {
	return context.WithValue(ctx, textStreamKey{}, sink)
}

// StreamText hands text to ctx's sink. Without one nobody is watching the call,
// as when it writes a summary, and the text only counts once it is complete.
func StreamText(ctx context.Context, text string) {
	if sink, ok := ctx.Value(textStreamKey{}).(func(string)); ok && text != "" {
		sink(text)
	}
}
