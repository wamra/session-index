package provider

import (
	"context"
	"sync/atomic"
)

// Usage adds up the tokens the provider reports for the calls made with a
// context from WithUsage. A provider that reports none leaves it at zero.
type Usage struct{ In, Out atomic.Int64 }

type usageKey struct{}

// WithUsage returns ctx with u attached: Embed and Summarize calls made with
// it add their reported token counts to u.
func WithUsage(ctx context.Context, u *Usage) context.Context {
	return context.WithValue(ctx, usageKey{}, u)
}

// addUsage adds a call's reported tokens to the Usage ctx carries, if any.
func addUsage(ctx context.Context, in, out int64) {
	if u, _ := ctx.Value(usageKey{}).(*Usage); u != nil {
		u.In.Add(in)
		u.Out.Add(out)
	}
}
