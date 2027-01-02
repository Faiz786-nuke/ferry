// Command ferry-control serves the API and the dashboard.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"ferry/internal/app"
	"ferry/internal/auth"
	"ferry/internal/httpapi"
	"ferry/internal/httpx"
	"ferry/internal/store"

	"github.com/prometheus/client_golang/prometheus"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] != "healthcheck" {
		if err := command(os.Args[1], os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ferry-control:", httpx.Scrub(err.Error()))
			os.Exit(1)
		}
		return
	}
	app.Main("ferry-control", serve)
}

const usage = `Usage: ferry-control [command]

Without a command, serves the API and dashboard.

  migrate                                 update the control database
  create-project -name N -admin EMAIL     add a project and its first admin
  create-token -project N -name T -role R add a token and print it once
  healthcheck [URL]                       exit 0 when healthy`

func command(name string, args []string) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	n := fs.String("name", "", "name")
	admin := fs.String("admin", "", "email address of the first admin")
	project := fs.String("project", "", "project name")
	role := fs.String("role", "", "viewer, operator, approver, admin or proxy")
	owner := fs.String("owner", "", "person answerable for the token")
	days := fs.Int("days", 90, "days until the token expires")
	switch name {
	case "migrate", "create-project", "create-token":
	default:
		fmt.Println(usage)
		if name == "help" || name == "-h" || name == "--help" {
			return nil
		}
		return fmt.Errorf("unknown command %q", name)
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx := context.Background()
	var v app.Vars
	dsn := v.Need("FERRY_DATABASE_URL")
	if err := v.Err(); err != nil {
		return err
	}
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	const actor = "ferry-control command"
	switch name {
	case "migrate":
		return st.Migrate(ctx)
	case "create-project":
		p, err := st.CreateProject(ctx, *n, *admin, actor)
		if err == nil {
			fmt.Println(p.ID)
		}
		return err
	default:
		if !auth.Role(*role).Valid() || *n == "" || *days < 1 || *days > 365 {
			return fmt.Errorf("-name, a valid -role and -days from 1 to 365 are required")
		}
		p, err := st.ProjectByName(ctx, *project)
		if err != nil {
			return fmt.Errorf("project %q: %w", *project, err)
		}
		if *owner == "" {
			*owner = "token:" + *n
		}
		secret, _, err := st.CreateToken(ctx, p.ID, *n, auth.Role(*role), time.Duration(*days)*24*time.Hour, strings.ToLower(*owner), actor)
		if err == nil {
			fmt.Println(secret)
		}
		return err
	}
}

func serve(ctx context.Context, log *slog.Logger, reg *prometheus.Registry) error {
	var v app.Vars
	dsn := v.Need("FERRY_DATABASE_URL")
	base := v.Need("FERRY_BASE_URL")
	allow := v.Need("FERRY_UPSTREAM_ALLOW")
	issuer := v.Get("FERRY_OIDC_ISSUER", "")
	client, secret := v.Get("FERRY_OIDC_CLIENT_ID", ""), v.Get("FERRY_OIDC_CLIENT_SECRET", "")
	trusted, err := httpx.ParseTrusted(v.Get("FERRY_TRUSTED_PROXIES", ""))
	addr, admin := v.Get("FERRY_LISTEN", ":8080"), v.Get("FERRY_ADMIN_LISTEN", ":9090")
	if err := v.Err(); err != nil {
		return err
	}
	if err != nil {
		return fmt.Errorf("FERRY_TRUSTED_PROXIES: %w", err)
	}
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	if v.Get("FERRY_AUTO_MIGRATE", "false") == "true" {
		if err := st.Migrate(ctx); err != nil {
			return err
		}
	}
	cfg := httpapi.Config{Store: st, Log: log, Metrics: reg, BaseURL: base, Trusted: trusted,
		UpstreamAllow: strings.FieldsFunc(allow, func(r rune) bool { return r == ',' || r == ' ' })}
	if issuer != "" {
		if cfg.OIDC, err = httpapi.NewOIDC(ctx, issuer, client, secret, base); err != nil {
			return fmt.Errorf("sign-in provider: %w", err)
		}
	}
	api := httpapi.New(cfg)
	srv := &http.Server{Addr: addr, Handler: api.Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 15 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10}
	log.Info("listening", "addr", addr)
	return app.Group(ctx,
		func(ctx context.Context) error { return httpx.Serve(ctx, srv, 25*time.Second) },
		api.Watch,
		func(ctx context.Context) error { return app.Admin(ctx, admin, reg, st.Ping) })
}
