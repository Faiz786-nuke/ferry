// Command ferry is the command-line client.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"ferry/internal/app"
	"ferry/internal/httpapi"
	"ferry/internal/httpx"
	"ferry/internal/migration"
	"ferry/internal/pgmove"
	"ferry/internal/replay"
)

const usage = `Usage: ferry <command> [options]

  list                              list migrations
  create -name N -spec FILE         create a migration from a JSON file
  status ID [-json]                 show one migration
  watch ID [-until PHASE]           follow a migration until it ends or reaches a phase
  why ID [-json]                    explain what Ferry decided. Try other limits with
                                    -max-errors PERCENT, -max-slower TIMES, -ignore-below MS
  differences ID [-json]            say where the answers of both services differ
  requests ID [-json]               list requests worth a look: failed, repeated, slow and so on
  trace ID REQUEST [-json]          follow one request by the X-Request-Id of its answer
  code ID FILE                      show the code of both services side by side in the
                                    dashboard. FILE is the code.json of ferry convert
  report ID [-json]                 compare performance before and after, as Markdown
  do ID ACTION [-reason TEXT]       start, pause, resume, restart_step, request_cutover,
                                    approve_cutover, rollback or finalise
  verify                            replay recorded requests against both services
                                    (ferry verify -h explains the options)
  convert                           rewrite a Node.js service in Go or Rust, step by step
                                    (ferry convert -h explains the steps)
  version

Set FERRY_CONTROL_URL, FERRY_PROJECT_ID and FERRY_TOKEN (or FERRY_TOKEN_FILE).`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE) // so that sandboxes are removed
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "ferry:", httpx.Scrub(err.Error()))
		}
		os.Exit(1) //nolint:gocritic // nothing to clean up
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Println(usage)
		return flag.ErrHelp
	}
	cmd, args := args[0], args[1:]
	var pos []string // allow options after positional arguments
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos, args = append(pos, args[0]), args[1:]
	}
	fs := flag.NewFlagSet("ferry "+cmd, flag.ContinueOnError)
	switch cmd {
	case "version":
		fmt.Println(app.Version)
		return nil
	case "verify":
		return verify(ctx, fs, args)
	case "convert":
		return convertCmd(ctx, pos, args)
	case "help", "-h", "--help":
		fmt.Println(usage)
		return nil
	}
	name, spec := fs.String("name", "", "migration name"), fs.String("spec", "", "JSON file")
	asJSON, until, reason := fs.Bool("json", false, "print JSON"), fs.String("until", "", "phase to wait for"), fs.String("reason", "", "shown in the history")
	errorsPct, slower, floor := fs.String("max-errors", "", "rise in failed requests that matters, in percent"), fs.String("max-slower", "", "how many times slower is too slow"), fs.String("ignore-below", "", "response time in ms that is always fast enough")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	need := func(n int) error {
		if len(pos) != n {
			fmt.Println(usage)
			return fmt.Errorf("%s needs %d arguments", cmd, n)
		}
		return nil
	}
	switch cmd {
	case "list":
		var out struct{ Migrations []migration.Migration }
		if err := c.call(ctx, "GET", "", nil, &out); err != nil {
			return err
		}
		for _, m := range out.Migrations {
			fmt.Printf("%s  %-24s %-12s %3d%%\n", m.ID, m.Name, m.Phase, m.Weight())
		}
		return nil
	case "create":
		b, err := os.ReadFile(*spec)
		if err != nil {
			return err
		}
		var m migration.Migration
		if err := c.call(ctx, "POST", "", map[string]any{"name": *name, "spec": json.RawMessage(b)}, &m); err != nil {
			return err
		}
		fmt.Println(m.ID)
		return nil
	case "status":
		if err := need(1); err != nil {
			return err
		}
		var st httpapi.Status
		if err := c.call(ctx, "GET", "/"+pos[0]+"/status", nil, &st); err != nil {
			return err
		}
		if *asJSON {
			e := json.NewEncoder(os.Stdout)
			e.SetIndent("", "  ")
			return e.Encode(st)
		}
		fmt.Println(line(st))
		return nil
	case "why":
		if err := need(1); err != nil {
			return err
		}
		q := url.Values{}
		for name, v := range map[string]string{"max_errors_percent": *errorsPct, "max_latency_ratio": *slower, "latency_floor_ms": *floor} {
			if v != "" {
				q.Set(name, v)
			}
		}
		var d httpapi.Decisions
		if err := c.call(ctx, "GET", "/"+pos[0]+"/decisions?"+q.Encode(), nil, &d); err != nil {
			return err
		}
		if *asJSON {
			e := json.NewEncoder(os.Stdout)
			e.SetIndent("", "  ")
			return e.Encode(d)
		}
		explain(os.Stdout, d)
		return nil
	case "differences":
		if err := need(1); err != nil {
			return err
		}
		var d httpapi.Differences
		if err := c.call(ctx, "GET", "/"+pos[0]+"/differences", nil, &d); err != nil {
			return err
		}
		if *asJSON {
			e := json.NewEncoder(os.Stdout)
			e.SetIndent("", "  ")
			return e.Encode(d)
		}
		fmt.Print(d.Text())
		return nil
	case "requests":
		if err := need(1); err != nil {
			return err
		}
		var rs httpapi.Requests
		if err := c.call(ctx, "GET", "/"+pos[0]+"/requests", nil, &rs); err != nil {
			return err
		}
		if *asJSON {
			e := json.NewEncoder(os.Stdout)
			e.SetIndent("", "  ")
			return e.Encode(rs)
		}
		for _, r := range rs.Requests {
			fmt.Printf("%s  %-26s  %-8s  %3d  %8.2f ms  %s\n", r.At.Local().Format(time.DateTime), r.ID, r.Kept, r.Status, float64(r.Took)/1e3, r.Name())
		}
		return nil
	case "trace":
		if err := need(2); err != nil {
			return err
		}
		var t httpapi.Trail
		if err := c.call(ctx, "GET", "/"+pos[0]+"/requests/"+url.PathEscape(pos[1]), nil, &t); err != nil {
			return err
		}
		if *asJSON {
			e := json.NewEncoder(os.Stdout)
			e.SetIndent("", "  ")
			return e.Encode(t)
		}
		fmt.Print(t.Text())
		return nil
	case "code":
		if err := need(2); err != nil {
			return err
		}
		b, err := os.ReadFile(pos[1])
		if err != nil {
			return err
		}
		if err := c.call(ctx, "PUT", "/"+pos[0]+"/code", json.RawMessage(b), nil); err != nil {
			return err
		}
		fmt.Println("Saved. Open the migration in the dashboard and choose Code.")
		return nil
	case "report":
		if err := need(1); err != nil {
			return err
		}
		var p httpapi.Performance
		if err := c.call(ctx, "GET", "/"+pos[0]+"/performance", nil, &p); err != nil {
			return err
		}
		if *asJSON {
			e := json.NewEncoder(os.Stdout)
			e.SetIndent("", "  ")
			return e.Encode(p)
		}
		fmt.Print(p.Markdown())
		return nil
	case "watch":
		if err := need(1); err != nil {
			return err
		}
		last := ""
		for {
			var st httpapi.Status
			if err := c.call(ctx, "GET", "/"+pos[0]+"/status", nil, &st); err != nil {
				return err
			}
			if l := line(st); l != last {
				fmt.Println(time.Now().Format("15:04:05"), l)
				last = l
			}
			p := st.Migration.Phase
			if p == migration.Phase(*until) || p == migration.Finalised {
				return nil
			}
			if p == migration.RolledBack {
				return errors.New("the migration was rolled back")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
	case "do":
		if err := need(2); err != nil {
			return err
		}
		var m migration.Migration
		if err := c.call(ctx, "GET", "/"+pos[0], nil, &m); err != nil {
			return err
		}
		if err := c.call(ctx, "POST", "/"+pos[0]+"/actions", map[string]any{"action": pos[1], "version": m.Version, "reason": *reason}, &m); err != nil {
			return err
		}
		fmt.Printf("%s is now in %s\n", m.Name, m.Phase)
		return nil
	}
	fmt.Println(usage)
	return fmt.Errorf("unknown command %q", cmd)
}

// explain prints each change, and the last check.
func explain(w io.Writer, d httpapi.Decisions) {
	if len(d.Decisions) == 0 {
		fmt.Fprintln(w, "nothing decided yet")
		return
	}
	highest := 0.0
	for i, o := range d.Decisions {
		highest = max(highest, o.Score)
		if o.With.To == "" && !o.Differs && i+1 < len(d.Decisions) {
			continue
		}
		what := "stay"
		if o.With.To != "" {
			what = "go to " + string(o.With.To)
		}
		fmt.Fprintf(w, "%s  %-12s evidence %3.0f%%  %s: %s\n", o.At.Local().Format(time.DateTime), o.State.Phase, highest*100, what, o.With.Reason)
		highest = 0
	}
	if d.Decisions[len(d.Decisions)-1].Differs {
		fmt.Fprintln(w, "Ferry really decided otherwise here, so nothing is known about what would have come next.")
	} else if d.Tried {
		fmt.Fprintf(w, "These limits would have changed none of the %d decisions.\n", d.Recorded)
	}
}

func line(st httpapi.Status) string {
	return fmt.Sprintf("%s  %s  %d%% on the new service  %s", st.Migration.Name, st.Migration.Phase, st.Weight, st.Next)
}

type client struct{ base, token string }

func newClient() (*client, error) {
	var v app.Vars
	c := &client{base: strings.TrimSuffix(v.Need("FERRY_CONTROL_URL"), "/") + "/v1/projects/" + v.Need("FERRY_PROJECT_ID") + "/migrations", token: v.Need("FERRY_TOKEN")}
	return c, v.Err()
}

func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 == 2 && out == nil {
		return nil
	} else if res.StatusCode/100 == 2 {
		return json.Unmarshal(b, out)
	}
	var p struct {
		Title, Detail string
		RequestID     string `json:"request_id"`
		Fields        []migration.FieldError
	}
	_ = json.Unmarshal(b, &p)
	msg := strings.TrimSuffix(p.Title+". "+p.Detail, ". ")
	for _, f := range p.Fields {
		msg += "\n  " + f.Error()
	}
	return fmt.Errorf("%s (status %d, request %s)", msg, res.StatusCode, p.RequestID)
}

func verify(ctx context.Context, fs *flag.FlagSet, args []string) error {
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Usage: ferry verify -legacy-url URL -candidate-url URL -requests FILE [options]

Sends every recorded request to both services and compares the answers. Start
each service on its own copy of the same database: writes are really made.
To compare the rows too, set FERRY_DSN_LEGACY and FERRY_DSN_CANDIDATE.

`)
		fs.PrintDefaults()
	}
	legacy, candidate := fs.String("legacy-url", "", "old service"), fs.String("candidate-url", "", "new service")
	file, spec := fs.String("requests", "", "recording made with FERRY_RECORD_FILE, one JSON object per line"), fs.String("spec", "", "migration JSON file, for its ignore_fields")
	schemas, ignore := fs.String("schemas", "public", "schemas to compare"), fs.String("ignore-columns", "", "for example orders.updated_at,*.created_at")
	var header headerFlag
	fs.Var(&header, "header", "extra header such as 'Authorization: Bearer x' (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *legacy == "" || *candidate == "" || *file == "" {
		fs.Usage()
		return errors.New("-legacy-url, -candidate-url and -requests are required")
	}
	var s migration.Spec
	if *spec != "" {
		b, err := os.ReadFile(*spec)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
	}
	f, err := os.Open(*file)
	if err != nil {
		return err
	}
	defer f.Close()
	rep, err := replay.Run(ctx, f, *legacy, *candidate, s.Routes, header)
	if err != nil {
		return err
	}
	fmt.Printf("%d requests replayed, %d answered differently\n", rep.Requests, rep.Different)
	for _, d := range rep.Differences {
		fmt.Println("  " + d)
	}
	bad := rep.Different > 0 || rep.Requests == 0
	da, db := os.Getenv("FERRY_DSN_LEGACY"), os.Getenv("FERRY_DSN_CANDIDATE")
	if da != "" && db != "" {
		a, err := pgmove.OpenPool(ctx, da)
		if err != nil {
			return err
		}
		defer a.Close()
		b, err := pgmove.OpenPool(ctx, db)
		if err != nil {
			return err
		}
		defer b.Close()
		res, err := pgmove.Compare(ctx, a, b, pgmove.CompareOptions{Schemas: strings.Split(*schemas, ","), IgnoreColumns: strings.Split(*ignore, ",")})
		if err != nil {
			return err
		}
		fmt.Printf("%d rows compared, %d different\n", res.Rows, res.Differences)
		for _, e := range res.Examples {
			fmt.Println("  " + e)
		}
		bad = bad || res.Differences > 0
	} else {
		fmt.Println("Rows not compared: FERRY_DSN_LEGACY and FERRY_DSN_CANDIDATE are not set")
	}
	if bad {
		return errors.New("the services do not match")
	}
	return nil
}

type headerFlag map[string]string

func (h *headerFlag) String() string { return "" }
func (h *headerFlag) Set(s string) error {
	k, v, ok := strings.Cut(s, ":")
	if !ok {
		return errors.New("write it as 'Name: value'")
	}
	if *h == nil {
		*h = headerFlag{}
	}
	(*h)[strings.TrimSpace(k)] = strings.TrimSpace(v)
	return nil
}
