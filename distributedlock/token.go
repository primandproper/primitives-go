package distributedlock

import "context"

// tokenContextKey is the context key a scoped lock's fencing token travels
// under.
type tokenContextKey struct{}

// ContextWithToken returns a copy of ctx carrying a held lock's fencing token.
// Every ScopedLocker calls it on the context it hands fn; it is exported for
// implementations outside this package.
func ContextWithToken(ctx context.Context, token uint64) context.Context {
	return context.WithValue(ctx, tokenContextKey{}, token)
}

// TokenFromContext returns the fencing token of the scoped lock ctx is running
// under, and false when ctx did not come from a ScopedLocker. Where scoped
// locks nest, it is the innermost one's.
func TokenFromContext(ctx context.Context) (uint64, bool) {
	token, ok := ctx.Value(tokenContextKey{}).(uint64)

	return token, ok
}
