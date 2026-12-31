// Command load sends steady traffic and reports what users would notice. It
// never retries. With -for it stops by itself and fails if any request failed.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func main() {
	url := flag.String("url", "http://localhost:8080", "address of the proxy")
	users := flag.Int("users", 10, "number of parallel users")
	limit := flag.Duration("for", 0, "how long to run; 0 means until stopped")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *limit)
		defer cancel()
	}
	var total, failed, slowest atomic.Int64
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *users}}
	send := func(user, method, path, body string) []byte {
		r, _ := http.NewRequest(method, *url+path, strings.NewReader(body))
		r.Header.Set("X-User", user)
		r.Header.Set("Content-Type", "application/json")
		start := time.Now()
		res, err := client.Do(r)
		total.Add(1)
		slowest.Store(max(slowest.Load(), int64(time.Since(start))))
		if err != nil {
			failed.Add(1)
			fmt.Println("failed:", method, path, err)
			return nil
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode >= 400 {
			failed.Add(1)
			fmt.Println("failed:", method, path, res.StatusCode, err)
			return nil
		}
		return b
	}
	var wg sync.WaitGroup
	for range *users {
		wg.Go(func() {
			for ctx.Err() == nil {
				user := fmt.Sprint("user-", rand.IntN(5000))
				var o struct{ ID int64 }
				if b := send(user, "POST", "/orders", fmt.Sprintf(`{"customer":%q,"item":"lamp","quantity":1,"price":"19.99"}`, user)); b != nil && json.Unmarshal(b, &o) == nil {
					send(user, "GET", fmt.Sprint("/orders/", o.ID), "")
					send(user, "GET", "/orders?customer="+user, "")
				}
				time.Sleep(time.Duration(20+rand.IntN(60)) * time.Millisecond)
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	last := int64(0)
	tick := time.NewTicker(5 * time.Second)
	for running := true; running; {
		select {
		case <-done:
			running = false
		case <-tick.C:
		}
		n := total.Load()
		fmt.Printf("%s  %d requests, %d failed in total, slowest %s\n", time.Now().Format("15:04:05"), n, failed.Load(), time.Duration(slowest.Swap(0)).Round(time.Millisecond))
		if n == last && running {
			fmt.Println("no answers arrived in the last 5 seconds")
		}
		last = n
	}
	if failed.Load() > 0 || total.Load() == 0 {
		os.Exit(1) //nolint:gocritic // everything has stopped already
	}
}
