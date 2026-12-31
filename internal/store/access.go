package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"ferry/internal/auth"

	"github.com/jackc/pgx/v5"
)

// Project is a group of migrations with its own members.
type Project struct {
	ID   string    `json:"id"`
	Name string    `json:"name"`
	Role auth.Role `json:"role,omitempty"`
}

// CreateProject adds a project and, when given, its first admin.
func (s *Store) CreateProject(ctx context.Context, name, adminEmail, actor string) (p Project, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO projects (name) VALUES ($1) RETURNING id::text, name`, name).Scan(&p.ID, &p.Name); err != nil {
			return translate(err)
		}
		if adminEmail != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO members VALUES ($1,$2,'admin')`, p.ID, strings.ToLower(adminEmail)); err != nil {
				return err
			}
		}
		return audit(ctx, tx, p.ID, nil, actor, "project.created", map[string]string{"name": name, "admin": adminEmail})
	})
	return p, err
}

// ProjectByName finds a project for the admin commands.
func (s *Store) ProjectByName(ctx context.Context, name string) (p Project, err error) {
	err = s.db.QueryRow(ctx, `SELECT id::text, name FROM projects WHERE name=$1`, name).Scan(&p.ID, &p.Name)
	return p, translate(err)
}

// Project loads a project by ID.
func (s *Store) Project(ctx context.Context, id string) (p Project, err error) {
	err = s.db.QueryRow(ctx, `SELECT id::text, name FROM projects WHERE id=$1`, id).Scan(&p.ID, &p.Name)
	return p, translate(err)
}

// ProjectsFor lists what a caller can see.
func (s *Store) ProjectsFor(ctx context.Context, pr auth.Principal) ([]Project, error) {
	q, args := `SELECT p.id::text, p.name, m.role FROM projects p JOIN members m ON m.project_id=p.id
		WHERE m.email=$1 ORDER BY p.name`, []any{pr.Person}
	if pr.TokenProject != "" {
		q, args = `SELECT id::text, name, $2::text FROM projects WHERE id=$1`, []any{pr.TokenProject, pr.TokenRole}
	}
	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, translate(err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Project])
}

// RoleIn returns a caller's role in a project, or auth.None.
func (s *Store) RoleIn(ctx context.Context, pr auth.Principal, project string) (auth.Role, error) {
	if pr.TokenProject != "" {
		if pr.TokenProject == project {
			return pr.TokenRole, nil
		}
		return auth.None, nil
	}
	var r auth.Role
	err := translate(s.db.QueryRow(ctx, `SELECT role FROM members WHERE project_id=$1 AND email=$2`, project, pr.Person).Scan(&r))
	if errors.Is(err, ErrNotFound) {
		return auth.None, nil
	}
	return r, err
}

// Member is a person's role in a project.
type Member struct {
	Email string    `json:"email"`
	Role  auth.Role `json:"role"`
}

// Members lists a project's people.
func (s *Store) Members(ctx context.Context, project string) ([]Member, error) {
	rows, err := s.db.Query(ctx, `SELECT email, role FROM members WHERE project_id=$1 ORDER BY email`, project)
	if err != nil {
		return nil, translate(err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Member])
}

// SetMember adds, changes or (with an empty role) removes a member. The last
// admin can't be removed.
func (s *Store) SetMember(ctx context.Context, project, email string, role auth.Role, actor string) error {
	email = strings.ToLower(email)
	return s.tx(ctx, func(tx pgx.Tx) error {
		// Lock the project so that two admins can't remove each other at once.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM projects WHERE id=$1 FOR UPDATE`, project); err != nil {
			return translate(err)
		}
		var err error
		if role == auth.None {
			_, err = tx.Exec(ctx, `DELETE FROM members WHERE project_id=$1 AND email=$2`, project, email)
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO members VALUES ($1,$2,$3) ON CONFLICT (project_id, email) DO UPDATE SET role=$3`, project, email, role)
		}
		if err != nil {
			return translate(err)
		}
		var admins int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM members WHERE project_id=$1 AND role='admin'`, project).Scan(&admins); err != nil {
			return err
		}
		if admins == 0 {
			return ErrLastAdmin
		}
		return audit(ctx, tx, project, nil, actor, "member.set", Member{email, role})
	})
}

// Token is an API token without its secret.
type Token struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Role      auth.Role  `json:"role"`
	Owner     string     `json:"owner"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// CreateToken returns the secret once. Only its hash is stored.
func (s *Store) CreateToken(ctx context.Context, project, name string, role auth.Role, ttl time.Duration, owner, actor string) (secret string, t Token, err error) {
	secret, hash := auth.NewToken()
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO api_tokens (project_id, name, hash, role, owner, expires_at)
			VALUES ($1,$2,$3,$4,$5,now()+$6::interval) RETURNING id::text, name, role, owner, created_at, expires_at, revoked_at`,
			project, name, hash, role, owner, ttl).Scan(&t.ID, &t.Name, &t.Role, &t.Owner, &t.CreatedAt, &t.ExpiresAt, &t.RevokedAt); err != nil {
			return translate(err)
		}
		return audit(ctx, tx, project, nil, actor, "token.created", map[string]any{"id": t.ID, "name": name, "role": role})
	})
	return secret, t, err
}

// Tokens lists a project's tokens.
func (s *Store) Tokens(ctx context.Context, project string) ([]Token, error) {
	rows, err := s.db.Query(ctx, `SELECT id::text, name, role, owner, created_at, expires_at, revoked_at
		FROM api_tokens WHERE project_id=$1 ORDER BY created_at DESC`, project)
	if err != nil {
		return nil, translate(err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Token])
}

// RevokeToken stops a token from working immediately.
func (s *Store) RevokeToken(ctx context.Context, project, id, actor string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE api_tokens SET revoked_at=now() WHERE id=$1 AND project_id=$2 AND revoked_at IS NULL`, id, project)
		if err != nil {
			return translate(err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit(ctx, tx, project, nil, actor, "token.revoked", map[string]string{"id": id})
	})
}

// PrincipalByToken authenticates an API token.
func (s *Store) PrincipalByToken(ctx context.Context, secret string) (p auth.Principal, err error) {
	var name string
	err = s.db.QueryRow(ctx, `SELECT project_id::text, name, role, owner FROM api_tokens
		WHERE hash=$1 AND revoked_at IS NULL AND expires_at > now()`, auth.Hash(secret)).Scan(&p.TokenProject, &name, &p.TokenRole, &p.Person)
	p.Label = p.Person + " (token " + name + ")"
	return p, translate(err)
}

// CreateSession records a sign-in and returns the cookie value.
func (s *Store) CreateSession(ctx context.Context, issuer, subject, email string, ttl time.Duration) (secret string, err error) {
	secret, hash := auth.NewSecret("")
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO users (issuer, subject, email) VALUES ($1,$2,$3)
			ON CONFLICT (issuer, subject) DO UPDATE SET email=$3 RETURNING id::text`, issuer, subject, strings.ToLower(email)).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO sessions VALUES ($1,$2,now()+$3::interval)`, hash, id, ttl)
		return err
	})
	return secret, err
}

// PrincipalBySession authenticates a browser.
func (s *Store) PrincipalBySession(ctx context.Context, secret string) (p auth.Principal, err error) {
	err = s.db.QueryRow(ctx, `SELECT u.email FROM sessions s JOIN users u ON u.id=s.user_id
		WHERE s.hash=$1 AND s.expires_at > now()`, auth.Hash(secret)).Scan(&p.Person)
	p.Label, p.Session = p.Person, true
	return p, translate(err)
}

// DeleteSession signs a browser out.
func (s *Store) DeleteSession(ctx context.Context, secret string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE hash=$1`, auth.Hash(secret))
	return err
}
