// Package oidctest is a tiny identity provider for tests. It signs everyone in.
package oidctest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"time"
)

// Provider can be told to misbehave.
type Provider struct {
	*httptest.Server
	mu       sync.Mutex
	key      *rsa.PrivateKey
	nonces   map[string]string // by code, so that sign-ins can overlap
	Email    string
	Verified bool
	// Edit changes the claims before signing. WrongKey signs with another key.
	Edit     func(map[string]any)
	WrongKey bool
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// New starts a provider for the client ID "ferry".
func New() *Provider {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	p := &Provider{key: key, nonces: map[string]string{}, Email: "admin@example.com", Verified: true}
	mux := http.NewServeMux()
	send := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		send(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/auth", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		send(w, map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "1", "alg": "RS256", "use": "sig",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		p.mu.Lock()
		code := rand.Text()
		p.nonces[code] = q.Get("nonce")
		p.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+url.QueryEscape(q.Get("state")), http.StatusSeeOther)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		nonce, ok := p.nonces[r.FormValue("code")]
		p.mu.Unlock()
		if !ok || r.FormValue("code_verifier") == "" {
			http.Error(w, "bad code", 400)
			return
		}
		send(w, map[string]any{"access_token": "x", "token_type": "Bearer", "id_token": p.sign(nonce)})
	})
	p.Server = httptest.NewServer(mux)
	return p
}

func (p *Provider) sign(nonce string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	claims := map[string]any{"iss": p.URL, "aud": "ferry", "sub": "sub-" + p.Email, "email": p.Email, "email_verified": p.Verified,
		"nonce": nonce, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
	if p.Edit != nil {
		p.Edit(claims)
	}
	key := p.key
	if p.WrongKey {
		key, _ = rsa.GenerateKey(rand.Reader, 2048)
	}
	body, _ := json.Marshal(claims)
	msg := b64([]byte(`{"alg":"RS256","kid":"1"}`)) + "." + b64(body)
	sum := sha256.Sum256([]byte(msg))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	return msg + "." + b64(sig)
}
