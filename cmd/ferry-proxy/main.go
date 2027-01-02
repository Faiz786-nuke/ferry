// Command ferry-proxy carries user traffic.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"ferry/internal/app"
	"ferry/internal/httpx"
	"ferry/internal/proxy"
	"ferry/internal/replay"

	"github.com/prometheus/client_golang/prometheus"
)

func main() {
	app.Main("ferry-proxy", func(ctx context.Context, log *slog.Logger, reg *prometheus.Registry) error {
		var v app.Vars
		control, token := v.Need("FERRY_CONTROL_URL"), v.Need("FERRY_TOKEN")
		project, mig := v.Need("FERRY_PROJECT_ID"), v.Need("FERRY_MIGRATION_ID")
		addr, admin := v.Get("FERRY_LISTEN", ":8080"), v.Get("FERRY_ADMIN_LISTEN", ":9090")
		cache, record := v.Get("FERRY_CACHE_FILE", ""), v.Get("FERRY_RECORD_FILE", "")
		cert, key := v.Get("FERRY_TLS_CERT_PATH", ""), v.Get("FERRY_TLS_KEY_PATH", "")
		trusted, err := httpx.ParseTrusted(v.Get("FERRY_TRUSTED_PROXIES", ""))
		if err := v.Err(); err != nil {
			return err
		}
		if err != nil {
			return fmt.Errorf("FERRY_TRUSTED_PROXIES: %w", err)
		}
		if strings.HasPrefix(control, "http://") {
			log.Warn("the control plane address isn't encrypted; use https outside a private network")
		}
		app.SpendMemoryOnSpeed()
		o := proxy.Options{Log: log, Metrics: reg, Trusted: trusted, Tracing: app.Tracing()}
		if record != "" {
			rec, err := replay.NewRecorder(record, 256<<20)
			if err != nil {
				return err
			}
			defer rec.Close()
			o.Record = rec.Record
			log.Warn("recording requests, including their bodies", "file", record)
		}
		p := proxy.New(o)
		defer p.Close()
		agent := &proxy.Agent{Proxy: p, ControlURL: control, Token: token, Project: project, Migration: mig,
			ProxyID: app.InstanceID(), CacheFile: cache, Client: &http.Client{}}
		srv := &http.Server{Addr: addr, Handler: p, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second, MaxHeaderBytes: 64 << 10}

		// Finish user requests first, and only then say goodbye: a switch must
		// keep waiting for a proxy that still has requests running.
		actx, stop := context.WithCancel(context.WithoutCancel(ctx))
		defer stop()
		gone := make(chan struct{})
		go func() { agent.Run(actx); close(gone) }()
		go func() {
			_ = app.Admin(actx, admin, reg, func(context.Context) error {
				if !p.Ready() || ctx.Err() != nil {
					return errors.New("not ready")
				}
				return nil
			})
		}()
		log.Info("listening", "addr", addr)
		if cert != "" {
			err = httpx.ServeTLS(ctx, srv, 30*time.Second, cert, key)
		} else {
			err = httpx.Serve(ctx, srv, 30*time.Second)
		}
		stop()
		<-gone
		return err
	})
}
