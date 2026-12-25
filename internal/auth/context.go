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

type assistantKey struct{}

// WithAssistant merkt den geprüften KI-Zugang im Kontext der Anfrage.
func WithAssistant(ctx context.Context, a AssistantAccess) context.Context {
	return context.WithValue(ctx, assistantKey{}, a)
}

// CurrentAssistant liefert den KI-Zugang; ohne einen hat er keinerlei Rechte.
func CurrentAssistant(ctx context.Context) AssistantAccess {
	a, _ := ctx.Value(assistantKey{}).(AssistantAccess)
	return a
}
