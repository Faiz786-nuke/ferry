// Command ferry-worker moves migrations forward and switches databases.
package main

import (
	"context"
	"log/slog"

	"ferry/internal/app"
	"ferry/internal/secrets"
	"ferry/internal/store"
	"ferry/internal/worker"

	"github.com/prometheus/client_golang/prometheus"
)

func main() {
	app.Main("ferry-worker", func(ctx context.Context, log *slog.Logger, reg *prometheus.Registry) error {
		var v app.Vars
		dsn, dir, admin := v.Need("FERRY_DATABASE_URL"), v.Get("FERRY_SECRETS_DIR", ""), v.Get("FERRY_ADMIN_LISTEN", ":9090")
		if err := v.Err(); err != nil {
			return err
		}
		st, err := store.Open(ctx, dsn)
		if err != nil {
			return err
		}
		defer st.Close()
		w := worker.New(st, secrets.Resolver{Dir: dir}, log, app.InstanceID(), reg)
		return app.Group(ctx,
			func(ctx context.Context) error { w.Run(ctx); return nil },
			func(ctx context.Context) error { return app.Admin(ctx, admin, reg, st.Ping) })
	})
}
