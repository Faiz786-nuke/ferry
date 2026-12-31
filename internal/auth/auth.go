// Package auth decides who a caller is and what they may do.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

// Role is a person's or token's level within one project.
type Role string

// Roles. Proxy is only for tokens used by ferry-proxy.
const (
	None     Role = ""
	Viewer   Role = "viewer"
	Operator Role = "operator"
	Approver Role = "approver"
	Admin    Role = "admin"
	Proxy    Role = "proxy"
)

// Permission is one thing a caller may do.
type Permission string

// Permissions.
const (
	Read     Permission = "read"
	Operate  Permission = "operate"
	Approve  Permission = "approve"
	Manage   Permission = "manage"
	RunProxy Permission = "run_proxy"
)

var grants = map[Role][]Permission{
	Viewer:   {Read},
	Operator: {Read, Operate},
	Approver: {Read, Operate, Approve},
	Admin:    {Read, Operate, Approve, Manage},
	Proxy:    {RunProxy},
}

// Can reports whether a role has a permission. Unknown roles have none.
func (r Role) Can(p Permission) bool {
	for _, g := range grants[r] {
		if g == p {
			return true
		}
	}
	return false
}

// Valid reports whether the role exists.
func (r Role) Valid() bool { _, ok := grants[r]; return ok }

// Principal is an authenticated caller.
type Principal struct {
	// Person is who is answerable: an email, or a token's owner. The two-person
	// rule compares this value, so nobody can approve with their own token.
	Person string
	// Label is what the audit log shows.
	Label string
	// Token callers are limited to one project and role. Both are empty for people.
	TokenProject string
	TokenRole    Role
	// Session is set for browser callers, which need cross-site protection.
	Session bool
}

const tokenPrefix = "ferry_"

// NewSecret returns a random secret and the hash that is stored in its place.
func NewSecret(prefix string) (secret string, hash []byte) {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails; see crypto/rand
	secret = prefix + base64.RawURLEncoding.EncodeToString(b)
	return secret, Hash(secret)
}

// NewToken returns an API token and its hash.
func NewToken() (string, []byte) { return NewSecret(tokenPrefix) }

// Hash is safe without salt or stretching because secrets have 256 random bits.
func Hash(secret string) []byte { h := sha256.Sum256([]byte(secret)); return h[:] }

// BearerToken extracts an API token from an Authorization header.
func BearerToken(header string) (string, bool) {
	scheme, tok, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(tok, tokenPrefix) || len(tok) != len(tokenPrefix)+43 {
		return "", false
	}
	return tok, true
}
