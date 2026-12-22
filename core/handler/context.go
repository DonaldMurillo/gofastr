package handler

import (
	"context"
	"sync"
)

type userKey struct{}
type userSlotKey struct{}
type credentialKey struct{}
type tenantKey struct{}
type tenantIDKey struct{}
type requestIDKey struct{}
type loggerKey struct{}

type userSlot struct {
	mu   sync.Mutex
	user any
}

func (s *userSlot) set(u any) {
	s.mu.Lock()
	s.user = u
	s.mu.Unlock()
}

func (s *userSlot) get() any {
	s.mu.Lock()
	u := s.user
	s.mu.Unlock()
	return u
}

// TrackUser installs a request-scoped slot that SetUser updates, so an outer
// middleware (such as telemetry) can observe the resolved principal after
// downstream auth middleware finishes without depending on middleware order.
func TrackUser(ctx context.Context) (context.Context, func() any) {
	slot := &userSlot{}
	if u, ok := GetUser(ctx); ok && u != nil {
		slot.user = u
	}
	return context.WithValue(ctx, userSlotKey{}, slot), slot.get
}

// SetUser stores user in ctx and drops the principal checks installed for
// the previous user.
func SetUser(ctx context.Context, user any) context.Context {
	if slot, _ := ctx.Value(userSlotKey{}).(*userSlot); slot != nil {
		slot.set(user)
	}
	if cur, _ := ctx.Value(principalCheckKey{}).(*principalChecks); cur != nil {
		ctx = context.WithValue(ctx, principalCheckKey{}, (*principalChecks)(nil))
	}
	if Credential(ctx) != "" {
		ctx = SetCredential(ctx, "")
	}
	return context.WithValue(ctx, userKey{}, user)
}

// SetCredential names the sign-in the user in ctx came from, as a digest and
// never the secret itself. Two sign-ins of one user have different names, so
// what one was allowed is never taken for the other. SetUser clears it.
func SetCredential(ctx context.Context, digest string) context.Context {
	return context.WithValue(ctx, credentialKey{}, digest)
}

// Credential returns what SetCredential stored, or "" when nothing did.
func Credential(ctx context.Context) string {
	digest, _ := ctx.Value(credentialKey{}).(string)
	return digest
}

// GetUser retrieves the user value from the context.
func GetUser(ctx context.Context) (any, bool) {
	u, ok := ctx.Value(userKey{}).(any)
	return u, ok
}

// SetTenant stores a tenant value in the context.
func SetTenant(ctx context.Context, tenant any) context.Context {
	return context.WithValue(ctx, tenantKey{}, tenant)
}

// GetTenant retrieves the tenant value from the context.
func GetTenant(ctx context.Context) (any, bool) {
	t, ok := ctx.Value(tenantKey{}).(any)
	return t, ok
}

// SetTenantID stores the tenant ID tenant scoping filters on.
func SetTenantID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, tenantIDKey{}, id)
}

// GetTenantID returns the tenant ID SetTenantID stored, or "" when none was.
func GetTenantID(ctx context.Context) string {
	id, _ := ctx.Value(tenantIDKey{}).(string)
	return id
}

// SetRequestID stores a request ID in the context.
func SetRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// GetRequestID retrieves the request ID from the context.
func GetRequestID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(requestIDKey{}).(string)
	return id, ok
}

// SetLogger stores a logger in the context.
func SetLogger(ctx context.Context, logger any) context.Context {
	return context.WithValue(ctx, loggerKey{}, logger)
}

// GetLogger retrieves the logger from the context.
func GetLogger(ctx context.Context) (any, bool) {
	l, ok := ctx.Value(loggerKey{}).(any)
	return l, ok
}
