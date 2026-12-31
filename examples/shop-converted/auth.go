package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/scrypt"
)

// user comes from the token, where both can have any type or be missing.
type user struct{ id, role any }

var secret = []byte(os.Getenv("JWT_SECRET"))

func init() {
	if len(secret) == 0 {
		panic("JWT_SECRET is required")
	}
}

// hashing allows four at a time, like Node. Each one needs 16 MB, so a burst of
// sign-ins could use up the memory.
var hashing = make(chan struct{}, 4)

func derive(password, salt string) ([]byte, error) {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	return scrypt.Key([]byte(password), []byte(salt), 16384, 8, 1, 32)
}

func hash(password string) (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	salt := hex.EncodeToString(b)
	key, err := derive(password, salt)
	return salt + ":" + hex.EncodeToString(key), err
}

func matches(password, stored string) (bool, error) {
	salt, text, _ := strings.Cut(stored, ":")
	want, err := hex.DecodeString(text)
	if err != nil {
		return false, err
	}
	got, err := derive(password, salt)
	return subtle.ConstantTimeCompare(got, want) == 1, err
}

// claims has the same order of fields as the old service.
type claims struct {
	jwt.Claims `json:"-"`
	Role       string `json:"role"`
	Iat        int64  `json:"iat"`
	Exp        int64  `json:"exp"`
	Sub        string `json:"sub"`
}

func sign(id, role string) (string, error) {
	now := time.Now().Unix()
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims{Role: role, Sub: id, Iat: now, Exp: now + 3600}).SignedString(secret)
}

// payload is any JSON value. The old service checks only the times in it.
type payload struct {
	jwt.Claims
	v any
}

func (p *payload) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &p.v) }

func verify(token string) (user, error) {
	var p payload
	if _, err := jwt.ParseWithClaims(token, &p, func(*jwt.Token) (any, error) { return secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithStrictDecoding(), jwt.WithoutClaimsValidation()); err != nil {
		return user{}, err
	}
	switch p.v.(type) {
	case nil:
		return user{}, errors.New("the token is empty")
	case string: // in JavaScript, every text has a function named sub
		return user{id: "function"}, nil
	}
	c, _ := p.v.(map[string]any)
	now := float64(time.Now().Unix())
	if v, ok := c["nbf"]; ok {
		if n, ok := v.(float64); !ok || n > now {
			return user{}, errors.New("the token isn't valid yet")
		}
	}
	if v, ok := c["exp"]; ok {
		if n, ok := v.(float64); !ok || now >= n {
			return user{}, errors.New("the token isn't valid any more")
		}
	}
	id := c["sub"]
	if id != nil { // the pg package sends every value as text
		if s, ok := id.(string); ok {
			id = s
		} else {
			b, err := json.Marshal(id)
			if err != nil {
				return user{}, err
			}
			id = string(b)
		}
	}
	return user{id, c["role"]}, nil
}

func (a *app) signedIn(r *request) error {
	parts := strings.Split(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(parts[0], "bearer") || len(parts) < 2 || parts[1] == "" {
		r.w.Header().Set("WWW-Authenticate", "Bearer")
		return problem{status: http.StatusUnauthorized, message: "sign in first"}
	}
	u, err := verify(parts[1])
	if err != nil {
		r.w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		return problem{status: http.StatusUnauthorized, message: "invalid token"}
	}
	r.user = u
	return nil
}

func (a *app) admin(r *request) error {
	if r.user.role != "admin" {
		return problem{status: http.StatusForbidden, message: "not allowed"}
	}
	return nil
}

func (a *app) register(r *request) error {
	b, err := check(r.parsed, field{name: "email", rule: isEmail, required: true}, field{name: "name", rule: isText(1, 80), required: true},
		field{name: "password", rule: isText(8, 100), required: true})
	if err != nil {
		return err
	}
	key, err := hash(b["password"].(string))
	if err != nil {
		return err
	}
	var u struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Name  string `json:"name"`
		Role  string `json:"role"`
	}
	err = a.db.QueryRow(r.Context(), `INSERT INTO users (email, name, password) VALUES (lower($1), $2, $3)
		ON CONFLICT (email) DO NOTHING RETURNING id::text, email, name, role`, b["email"], strings.TrimFunc(b["name"].(string), isSpace), key).
		Scan(&u.ID, &u.Email, &u.Name, &u.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return problem{status: http.StatusConflict, message: "this email address is taken"}
	}
	if err != nil {
		return err
	}
	token, err := sign(u.ID, u.Role)
	if err != nil {
		return err
	}
	r.w.Header().Set("Location", "/me")
	r.send(http.StatusCreated, map[string]any{"user": u, "token": token})
	return nil
}

func (a *app) login(r *request) error {
	b, err := check(r.parsed, field{name: "email", rule: isEmail, required: true}, field{name: "password", rule: isText(1, 100), required: true})
	if err != nil {
		return err
	}
	var id, role, stored string
	wrong := problem{status: http.StatusUnauthorized, message: "wrong email address or password"}
	err = a.db.QueryRow(r.Context(), "SELECT id::text, role, password FROM users WHERE email = lower($1)", b["email"]).Scan(&id, &role, &stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return wrong
	}
	if err != nil {
		return err
	}
	if ok, err := matches(b["password"].(string), stored); err != nil || !ok {
		return errors.Join(err, wrong)
	}
	token, err := sign(id, role)
	if err != nil {
		return err
	}
	r.send(http.StatusOK, map[string]any{"token": token, "expiresIn": 3600})
	return nil
}

func (a *app) me(r *request) error {
	var u struct {
		ID        string `json:"id"`
		Email     string `json:"email"`
		Name      string `json:"name"`
		Role      string `json:"role"`
		CreatedAt stamp  `json:"created_at"`
	}
	var created time.Time
	err := a.db.QueryRow(r.Context(), "SELECT id::text, email, name, role, created_at FROM users WHERE id = $1", r.user.id).
		Scan(&u.ID, &u.Email, &u.Name, &u.Role, &created)
	if err != nil {
		return missing(err)
	}
	u.CreatedAt = stamp(created)
	r.send(http.StatusOK, u)
	return nil
}

func missing(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	return err
}
