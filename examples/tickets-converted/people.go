package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
)

type person struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Role   string `json:"role"`
	active bool
}

func (p person) agent() bool { return p.Role == "agent" }

func (a *app) authenticate(r *request) (p person, err error) {
	key := fromLatin1(strings.Join(r.Header.Values("X-Api-Key"), ", "))
	if key == "" {
		return p, problem{status: http.StatusUnauthorized, title: "missing key"}
	}
	hash := sha256.Sum256([]byte(key))
	err = a.db.QueryRow(r.Context(), `SELECT id, name, role, active FROM people WHERE key_hash = $1 LIMIT 1`, hex.EncodeToString(hash[:])).
		Scan(&p.ID, &p.Name, &p.Role, &p.active)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return p, problem{status: http.StatusUnauthorized, title: "unknown key"}
	case err != nil:
		return p, err
	case !p.active:
		return p, problem{status: http.StatusForbidden, title: "key is disabled"}
	}
	return p, nil
}

func (a *app) me(r *request) error {
	sendJSON(r.w, http.StatusOK, contentType, r.person)
	return nil
}
