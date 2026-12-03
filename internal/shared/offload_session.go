package shared

import "context"

type offloadSessionHintKey struct{}

// WithOffloadSessionHint attaches an anonymized offload session hint to ctx.
func WithOffloadSessionHint(ctx context.Context, hint string) context.Context {
	return context.WithValue(ctx, offloadSessionHintKey{}, hint)
}

// OffloadSessionHint returns the anonymized offload session hint, if present.
func OffloadSessionHint(ctx context.Context) string {
	hint, _ := ctx.Value(offloadSessionHintKey{}).(string)
	return hint
}
