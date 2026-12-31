package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ferry/internal/auth"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// OIDC signs people in through an identity provider.
type OIDC struct {
	Issuer, Origin string
	oauth          oauth2.Config
	verifier       *oidc.IDTokenVerifier
}

// NewOIDC loads the provider's settings.
func NewOIDC(ctx context.Context, issuer, clientID, clientSecret, baseURL string) (*OIDC, error) {
	p, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(p.Endpoint().AuthURL)
	if err != nil {
		return nil, err
	}
	return &OIDC{Issuer: issuer, Origin: u.Scheme + "://" + u.Host, verifier: p.Verifier(&oidc.Config{ClientID: clientID}),
		oauth: oauth2.Config{ClientID: clientID, ClientSecret: clientSecret, Endpoint: p.Endpoint(),
			RedirectURL: strings.TrimSuffix(baseURL, "/") + "/auth/callback", Scopes: []string{oidc.ScopeOpenID, "email"}}}, nil
}

const sessionTTL = 8 * time.Hour

func (s *Server) cookie(name string) string {
	if s.secure {
		return "__Host-ferry_" + name
	}
	return "ferry_" + name
}

func (s *Server) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	//nolint:gosec // Secure is off only when the base URL is http, for local use
	c := &http.Cookie{Name: s.cookie(name), Value: value, Path: "/", HttpOnly: true, Secure: s.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(ttl.Seconds())}
	if ttl <= 0 {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

func (s *Server) authStart(w http.ResponseWriter, r *http.Request) {
	state, _ := auth.NewSecret("")
	nonce, _ := auth.NewSecret("")
	verifier := oauth2.GenerateVerifier()
	s.setCookie(w, "signin", state+"."+nonce+"."+verifier, 10*time.Minute)
	http.Redirect(w, r, s.OIDC.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusSeeOther)
}

var errSignInFailed = &apiError{Status: 400, Code: "sign_in_failed", Title: "Sign-in didn't work", Detail: "Go back to the sign-in page and try again."}

func (s *Server) authCallback(w http.ResponseWriter, r *http.Request) {
	secret, err := s.finishSignIn(r)
	s.setCookie(w, "signin", "", 0)
	if err != nil {
		s.Log.Warn("sign-in failed", "err", err)
		s.fail(w, r, false, errSignInFailed)
		return
	}
	s.setCookie(w, "session", secret, sessionTTL)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) finishSignIn(r *http.Request) (string, error) {
	ck, err := r.Cookie(s.cookie("signin"))
	if err != nil {
		return "", errors.New("no sign-in in progress")
	}
	parts := strings.Split(ck.Value, ".")
	if len(parts) != 3 || subtle.ConstantTimeCompare([]byte(parts[0]), []byte(r.URL.Query().Get("state"))) != 1 {
		return "", errors.New("state does not match")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	tok, err := s.OIDC.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(parts[2]))
	if err != nil {
		return "", errors.New("the provider refused the code")
	}
	raw, _ := tok.Extra("id_token").(string)
	id, err := s.OIDC.verifier.Verify(ctx, raw)
	if err != nil {
		return "", err
	}
	if subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(parts[1])) != 1 {
		return "", errors.New("nonce does not match")
	}
	var claims struct {
		Email    string `json:"email"`
		Verified bool   `json:"email_verified"`
	}
	if err := id.Claims(&claims); err != nil {
		return "", err
	}
	if claims.Email == "" || !claims.Verified {
		return "", errors.New("the provider has not verified this email address")
	}
	return s.Store.CreateSession(r.Context(), id.Issuer, id.Subject, claims.Email, sessionTTL)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ *call) error {
	if ck, err := r.Cookie(s.cookie("session")); err == nil {
		if err := s.Store.DeleteSession(r.Context(), ck.Value); err != nil {
			return err
		}
	}
	s.setCookie(w, "session", "", 0)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
	return nil
}
