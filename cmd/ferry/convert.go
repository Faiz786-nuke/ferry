package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"ferry/internal/convert"
	"ferry/internal/convert/sandbox"
	"ferry/internal/replay"
)

const convertUsage = `Usage: ferry convert <command> [options]

  check DIR                  say what Ferry can convert in a Node.js service
  start DIR [-target go|rust] [-out NEW] [-requests FILE] [-examples FILE] [-again]
                             record what the service does and prepare the new one
  next                       print the next task
  try                        build the new service and compare it with the old one
  add FILE                   add made-up requests, one JSON object per line
  skip -reason R 'ROUTE'     leave a route on the old service
  accept -reason R FILE:LINE accept code that no request can reach
  note TEXT                  keep a remark about the old service for the report
  prove                      run every check on the finished code, and write a
                             report, tests, a Dockerfile and a migration file
  report                     show the state of every route, and write the files again

Everything runs in a sandbox without internet access, and the old service isn't
changed. Ferry uses no AI service and needs no API key: a person or a coding
assistant writes the code. Values from -requests are never shown; use -examples
for made-up ones. Run the later commands in the folder of either service.`

func convertCmd(ctx context.Context, pos, args []string) error {
	fs := flag.NewFlagSet("ferry convert", flag.ContinueOnError)
	out, requests, examples := fs.String("out", "", ""), fs.String("requests", "", ""), fs.String("examples", "", "")
	language := fs.String("target", "go", "")
	again, reason, ignoreKey := fs.Bool("again", false, ""), fs.String("reason", "", ""), fs.Bool("ignore-api-key", false, "")
	fs.Usage = func() { fmt.Fprintln(fs.Output(), convertUsage) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	pos = append(pos, fs.Args()...)
	bad := func() error { fs.Usage(); return flag.ErrHelp }
	want := map[string]int{"check": 2, "start": 2, "next": 1, "try": 1, "add": 2, "skip": 2, "accept": 2, "note": 2, "prove": 1, "report": 1}
	if len(pos) == 0 || want[pos[0]] != len(pos) {
		return bad()
	}
	switch pos[0] {
	case "check":
		return convertCheck(ctx, pos[1])
	case "start":
		p, err := convert.Load(ctx, pos[1])
		if err != nil {
			return err
		}
		if *out == "" {
			*out = p.Dir + "-" + *language
		}
		if *requests == "" && p.Config.Requests != "" {
			*requests = filepath.Join(p.Dir, p.Config.Requests)
		}
		recorded, err := readRequests(*requests)
		if err != nil {
			return err
		}
		made, err := readRequests(*examples)
		if err != nil {
			return err
		}
		fmt.Println("Recording what the old service does...")
		s, err := convert.Start(ctx, p, *out, recorded, made, *language, *again)
		if err != nil {
			return err
		}
		defer s.Close()
		fmt.Printf("Ready. The new service is in %s\nGo there and run: ferry convert next\n", s.New)
		return nil
	}
	if os.Getenv("ANTHROPIC_API_KEY") != "" && pos[0] == "next" && !*ignoreKey {
		return errors.New("ANTHROPIC_API_KEY is set, so Claude Code would bill this work to that API account. Unset it to use your plan, or add -ignore-api-key")
	}
	s, err := convert.Open(".")
	if err != nil {
		return err
	}
	defer s.Close()
	switch pos[0] {
	case "next":
		if !s.Next(os.Stdout) {
			fmt.Println("Nothing left to write. Run every check with: ferry convert prove")
		}
		return nil
	case "try":
		done, err := s.Try(ctx, os.Stdout)
		if err == nil && !done {
			err = errors.New("not the same yet")
		}
		return err
	case "add":
		reqs, err := readRequests(pos[1])
		if err != nil {
			return err
		}
		if err := s.Add(ctx, reqs); err != nil {
			return err
		}
		fmt.Printf("Added %d requests.\n", len(reqs))
		return nil
	case "note":
		return s.Note(pos[1])
	case "prove":
		p, err := s.Prove(ctx, os.Stdout)
		if err != nil {
			return err
		}
		if err := s.Deliver(ctx, p); err != nil {
			return err
		}
		fmt.Println()
		s.Report(os.Stdout)
		fmt.Printf("\nDetails: %s\n", filepath.Join(s.New, "REPORT.md"))
		return nil
	case "report":
		s.Report(os.Stdout)
		return s.Redeliver(ctx)
	}
	if strings.TrimSpace(*reason) == "" {
		return errors.New("-reason is required")
	}
	if pos[0] == "skip" {
		return s.Skip(pos[1], *reason)
	}
	return s.Accept(pos[1], *reason)
}

func readRequests(file string) ([]replay.Request, error) {
	if file == "" {
		return nil, nil
	}
	f, err := os.Open(file) //nolint:gosec // named by the user
	if err != nil {
		return nil, err
	}
	defer f.Close()
	reqs, err := convert.ReadRequests(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return reqs, nil
}

func convertCheck(ctx context.Context, dir string) (err error) {
	p, err := convert.Load(ctx, dir)
	if err != nil {
		return err
	}
	stop, attend := p.Look()
	fmt.Printf("Service:  %s\nStarts:   %s\nFiles:    %d\n", p.Dir, strings.Join(p.Config.Start, " "), len(p.Files))
	show("Left out, nobody gets to see these", p.KeptOut)
	show("Can't be converted", stop)
	show("Needs attention", attend)
	if len(stop) > 0 {
		return errors.New("this service can't be converted yet")
	}
	fmt.Println("\nStarting the service in a sandbox...")
	s, err := sandbox.Open(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	leaks, err := convert.Leaks(ctx, s, p)
	if err != nil {
		return err
	}
	show("May hold a secret, so these files are left out of tasks", leaks)
	o, err := convert.Install(ctx, s, p)
	if err != nil {
		return err
	}
	framework, routes, err := o.Routes(ctx)
	if err != nil {
		return err
	}
	if framework != "" {
		fmt.Printf("\nIt works. %s, %d routes:\n", framework, len(routes))
	} else {
		fmt.Printf("\nIt works. It uses no framework that Ferry knows, so Ferry can't read its routes by itself.\n")
		if len(routes) == 0 {
			fmt.Printf("List them in %s:\n  {\"routes\": [{\"method\": \"GET\", \"path\": \"/orders/:id\"}]}\n", convert.ConfigFile)
			return nil
		}
		fmt.Printf("%s lists %d:\n", convert.ConfigFile, len(routes))
	}
	for _, r := range routes {
		fmt.Println("  " + r.String())
	}
	if len(p.Schema) == 0 {
		fmt.Printf("\nIf it uses a database, name the schema in %s: {\"schema\": \"schema.sql\"}. A folder with SQL migrations works too\n", convert.ConfigFile)
	}
	return nil
}

func show(title string, notes []convert.Note) {
	if len(notes) == 0 {
		return
	}
	fmt.Printf("\n%s:\n", title)
	for i, n := range notes {
		if i == 30 {
			fmt.Printf("  and %d more\n", len(notes)-i)
			break
		}
		fmt.Printf("  %-32s %s\n", n.Where, n.What)
	}
}
