package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"homecloud/internal/auth"
	"homecloud/internal/config"
)

const oidcFlowCookie = "homecloud_oidc_flow"

// oidcLogin führt die Anmeldung über einen OpenID-Connect-Anbieter aus
// (Authorization-Code-Flow mit PKCE). Zwischen start und callback merkt ein
// kurzlebiges Cookie, was die Browser angefangen haben; der state ist ein
// Schlüssel davon, sodass niemand fremde Abläufe einschleusen kann.
type oidcLogin struct {
	oauth2   *oauth2.Config
	verifier *oidc.IDTokenVerifier
	key      []byte // HMAC-Schlüssel für den state, gilt bis zum Neustart
	allowed  map[string]struct{}
}

// newOIDC baut die Anmeldung nach der Konfiguration. Der Anbieter wird dabei
// über seine Adresse entdeckt (OpenID-Discovery).
func newOIDC(ctx context.Context, cfg config.OIDC) (*oidcLogin, error) {
	if cfg.Issuer == "" || cfg.ClientID == "" {
		return nil, errors.New("oidc: issuer und client_id brauchen eine Angabe")
	}
	if cfg.RedirectURL == "" {
		return nil, errors.New("oidc: redirect_url braucht eine Angabe")
	}
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	provider, err := oidc.NewProvider(dialCtx, cfg.Issuer)
	if err != nil {
		return nil, err
	}

	oauthCfg := &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		RedirectURL:  cfg.RedirectURL,
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
		Endpoint:     provider.Endpoint(),
	}
	if cfg.ClientSecret == "" {
		// Öffentlicher Client: alles in den Formularbody, kein Basic-Header.
		oauthCfg.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	}

	o := &oidcLogin{
		oauth2:   oauthCfg,
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		key:      []byte(rand.Text()),
	}
	if len(cfg.AllowedUsers) > 0 {
		o.allowed = make(map[string]struct{}, len(cfg.AllowedUsers))
		for _, name := range cfg.AllowedUsers {
			if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
				o.allowed[name] = struct{}{}
			}
		}
	}
	return o, nil
}

// state ist der HMAC auf den Cookiesatz des laufenden Ablaufs. Wer das Cookie
// nicht setzt, kann keinen passenden state erraten.
func (o *oidcLogin) state(flow string) string {
	m := hmac.New(sha256.New, o.key)
	m.Write([]byte(flow))
	return hex.EncodeToString(m.Sum(nil))
}

// start schickt den Browser zum Anbieter. Der flow enthält Nonce und
// PKCE-Prüfer, durch einen Punkt getrennt. Der Prüfer ist nach RFC 7636
// 43 bis 128 Zeichen lang; der Nonce von Hand erzeugt ist kürzer, aber egal.
func (o *oidcLogin) start(w http.ResponseWriter, r *http.Request) {
	nonce, pruefer := rand.Text(), oauth2.GenerateVerifier()
	flow := nonce + "." + pruefer
	setCookie(w, r, oidcFlowCookie, flow, 10*time.Minute)
	loginURL := o.oauth2.AuthCodeURL(o.state(flow),
		oauth2.SetAuthURLParam("nonce", nonce),
		oauth2.S256ChallengeOption(pruefer))
	http.Redirect(w, r, loginURL, http.StatusSeeOther)
}

// callback holt die Browser vom Anbieter zurück, prüft die Antwort und legt
// eine Sitzung an. Fehler führen zurück zur Login-Seite, damit Name und
// Passwort als Ausweg bleiben.
func (s *server) oidcCallback(o *oidcLogin) http.HandlerFunc {
	zurueck := func(w http.ResponseWriter, r *http.Request, grund string, err error, grundtext string) {
		slog.Warn("OIDC-Anmeldung fehlgeschlagen", "grund", grund, "err", err)
		http.SetCookie(w, &http.Cookie{Name: oidcFlowCookie, Value: "", Path: "/", MaxAge: -1})
		http.Redirect(w, r, "/login?error="+url.QueryEscape(grundtext), http.StatusSeeOther)
	}

	return func(w http.ResponseWriter, r *http.Request) {
		const abgelehnt = "Die Anmeldung beim Anbieter hat nicht geklappt. Bitte versuche es erneut."
		if meldung := r.URL.Query().Get("error"); meldung != "" {
			zurueck(w, r, "anbieter", errors.New(meldung), abgelehnt)
			return
		}
		c, err := r.Cookie(oidcFlowCookie)
		if err != nil {
			zurueck(w, r, "kein_cookie", err, abgelehnt)
			return
		}
		nonce, pruefer, ok := strings.Cut(c.Value, ".")
		if !ok || nonce == "" || pruefer == "" {
			zurueck(w, r, "cookie_ungueltig", errors.New(" Format"), abgelehnt)
			return
		}
		if subtle.ConstantTimeCompare([]byte(o.state(c.Value)), []byte(r.URL.Query().Get("state"))) != 1 {
			zurueck(w, r, "state", errors.New("state passt nicht zum angefangenen Ablauf"), abgelehnt)
			return
		}

		ctx := r.Context()
		antwort, err := o.oauth2.Exchange(ctx, r.URL.Query().Get("code"),
			oauth2.VerifierOption(pruefer))
		if err != nil {
			zurueck(w, r, "code_umtausch", err, abgelehnt)
			return
		}
		roh, ok := antwort.Extra("id_token").(string)
		if !ok {
			zurueck(w, r, "id_token_fehlt", errors.New("Antwort ohne id_token"), abgelehnt)
			return
		}
		idToken, err := o.verifier.Verify(ctx, roh)
		if err != nil {
			zurueck(w, r, "id_token_pruefen", err, abgelehnt)
			return
		}
		if idToken.Nonce != nonce {
			zurueck(w, r, "nonce", errors.New("nonce passt nicht zum angefangenen Ablauf"), abgelehnt)
			return
		}

		var angaben struct {
			Subject           string `json:"sub"`
			PreferredUsername string `json:"preferred_username"`
			Email             string `json:"email"`
		}
		if err := idToken.Claims(&angaben); err != nil {
			zurueck(w, r, "claims", err, abgelehnt)
			return
		}
		name := angaben.PreferredUsername
		if name == "" {
			name = angaben.Email
		}
		if name == "" {
			name = angaben.Subject
		}
		if o.allowed != nil {
			if _, ok := o.allowed[strings.ToLower(name)]; !ok {
				zurueck(w, r, "nicht_erlaubt", errors.New(name),
					"Dieser Benutzer darf Homecloud nicht benutzen.")
				return
			}
		}

		token, err := s.auth.LoginOIDC(ctx, angaben.Subject, name)
		if err != nil {
			zurueck(w, r, "sitzung", err, abgelehnt)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: oidcFlowCookie, Value: "", Path: "/", MaxAge: -1})
		setCookie(w, r, sessionCookie, token, auth.SessionDuration)
		slog.Info("Angemeldet über den Anbieter", "benutzer", name)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}
