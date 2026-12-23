package auth

import "context"

type userKey struct{}

// WithUser merkt den angemeldeten Benutzer im Kontext der Anfrage.
func WithUser(ctx context.Context, user User) context.Context {
	return context.WithValue(ctx, userKey{}, user)
}

// CurrentUser liefert den angemeldeten Benutzer. Hinter requireLogin ist er
// immer gesetzt.
func CurrentUser(ctx context.Context) User {
	user, _ := ctx.Value(userKey{}).(User)
	return user
}
