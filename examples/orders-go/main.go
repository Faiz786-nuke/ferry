// Command orders-go is the sample "new" service. It answers exactly like
// examples/orders-node. With ORDERS_ALLOW_FAULTS=1, tests can break it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const cols = "id, customer, item, quantity, price::text, status, created_at, updated_at"

type stamp time.Time

func (t stamp) MarshalJSON() ([]byte, error) { //nolint:unparam // the interface needs the error
	return []byte(`"` + time.Time(t).UTC().Format("2006-01-02T15:04:05.000Z") + `"`), nil
}

type order struct {
	ID        int64  `json:"id"`
	Customer  string `json:"customer"`
	Item      string `json:"item"`
	Quantity  int    `json:"quantity"`
	Price     string `json:"price"`
	Status    string `json:"status"`
	CreatedAt stamp  `json:"created_at"`
	UpdatedAt stamp  `json:"updated_at"`
}

func scan(r pgx.Row) (o order, err error) {
	var c, u time.Time
	err = r.Scan(&o.ID, &o.Customer, &o.Item, &o.Quantity, &o.Price, &o.Status, &c, &u)
	o.CreatedAt, o.UpdatedAt = stamp(c), stamp(u)
	return o, err
}

func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type problem struct {
	Error string `json:"error"`
}

var (
	priceRe = regexp.MustCompile(`^\d{1,10}\.\d{2}$`)
	fault   atomic.Value // "", wrong-data, fail-reads or fail-writes
)

func text(s string) bool { return s != "" && len([]rune(s)) <= 200 }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	cfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		slog.Error("DATABASE_URL is not valid")
		os.Exit(1) //nolint:gocritic // nothing to clean up yet
	}
	cfg.MaxConns = 20
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		slog.Error("database", "err", err)
		os.Exit(1)
	}
	fault.Store("")

	answer := func(w http.ResponseWriter, status int, o order, err error) {
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			send(w, 404, problem{"not found"})
		case err != nil:
			slog.Error("query", "err", err)
			send(w, 500, problem{"internal"})
		default:
			if fault.Load() == "wrong-data" {
				o.Quantity++
			}
			send(w, status, o)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { send(w, 200, map[string]bool{"ok": true}) })
	mux.HandleFunc("POST /orders", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Customer, Item, Price string
			Quantity              int
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&b); err != nil {
			var wrongType *json.UnmarshalTypeError
			if errors.As(err, &wrongType) {
				send(w, 400, problem{"invalid order"})
			} else {
				send(w, 400, problem{"invalid JSON"})
			}
			return
		}
		if !text(b.Customer) || !text(b.Item) || b.Quantity < 1 || !priceRe.MatchString(b.Price) {
			send(w, 400, problem{"invalid order"})
			return
		}
		var key *string
		if k := r.Header.Get("Idempotency-Key"); k != "" {
			key = &k
		}
		o, err := scan(db.QueryRow(r.Context(), `INSERT INTO orders (customer, item, quantity, price, idempotency_key) VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT (idempotency_key) DO UPDATE SET idempotency_key = excluded.idempotency_key RETURNING `+cols, b.Customer, b.Item, b.Quantity, b.Price, key))
		answer(w, 201, o, err)
	})
	mux.HandleFunc("GET /orders", func(w http.ResponseWriter, r *http.Request) {
		rows, err := db.Query(r.Context(), `SELECT `+cols+` FROM orders WHERE customer=$1 ORDER BY id DESC LIMIT 20`, r.URL.Query().Get("customer"))
		if err != nil {
			answer(w, 0, order{}, err)
			return
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (order, error) { return scan(r) })
		if err != nil {
			answer(w, 0, order{}, err)
			return
		}
		if list == nil {
			list = []order{}
		}
		send(w, 200, map[string]any{"orders": list})
	})
	one := func(h func(w http.ResponseWriter, r *http.Request, id int64)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id < 0 || len(r.PathValue("id")) > 15 {
				send(w, 404, problem{"not found"})
				return
			}
			h(w, r, id)
		}
	}
	mux.HandleFunc("GET /orders/{id}", one(func(w http.ResponseWriter, r *http.Request, id int64) {
		o, err := scan(db.QueryRow(r.Context(), `SELECT `+cols+` FROM orders WHERE id=$1`, id))
		answer(w, 200, o, err)
	}))
	mux.HandleFunc("PATCH /orders/{id}", one(func(w http.ResponseWriter, r *http.Request, id int64) {
		var b struct{ Status string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&b) != nil {
			send(w, 400, problem{"invalid JSON"})
			return
		}
		if !slices.Contains([]string{"new", "paid", "shipped"}, b.Status) {
			send(w, 400, problem{"invalid status"})
			return
		}
		o, err := scan(db.QueryRow(r.Context(), `UPDATE orders SET status=$2, updated_at=now() WHERE id=$1 RETURNING `+cols, id, b.Status))
		answer(w, 200, o, err)
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { send(w, 404, problem{"not found"}) })

	faults := os.Getenv("ORDERS_ALLOW_FAULTS") == "1"
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if faults {
			if r.Method == http.MethodPost && r.URL.Path == "/_fault" {
				b, _ := io.ReadAll(io.LimitReader(r.Body, 100))
				fault.Store(string(b))
				return
			}
			reads := r.Method == http.MethodGet
			if f := fault.Load(); r.URL.Path != "/healthz" && (f == "fail-reads" && reads || f == "fail-writes" && !reads) {
				send(w, 500, problem{"injected"})
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{Addr: ":" + port, Handler: h, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server", "err", err)
		os.Exit(1)
	}
}
