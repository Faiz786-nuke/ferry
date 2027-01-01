package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"ferry/internal/codeview"
	"ferry/internal/store"
)

const maxCode = 8 << 20

func (s *Server) saveCode(w http.ResponseWriter, r *http.Request, c *call) error {
	m, err := s.Store.Migration(r.Context(), c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	if ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); !strings.EqualFold(strings.TrimSpace(ct), "application/json") {
		return &apiError{Status: 415, Code: "unsupported_type", Title: "Send application/json"}
	}
	var in codeview.Comparison
	if err := decodeStrict(json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCode)), &in); err != nil {
		return err
	}
	if !in.Valid() {
		return badRequest("this isn't a code.json that ferry convert wrote")
	}
	if err := s.Store.SaveCode(r.Context(), c.project, m.ID, in, c.who.Label); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

func (s *Server) getCode(w http.ResponseWriter, r *http.Request, c *call) error {
	m, err := s.Store.Migration(r.Context(), c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	code, err := s.Store.Code(r.Context(), m.ID)
	if err != nil {
		return err
	}
	return reply(w, 200, code)
}

type codeLine struct {
	N      int
	Tokens []codeview.Token
}

type codePage struct {
	Saved  *store.SavedCode
	Facts  []codeFact
	Routes []codeRoute
	Proven int
	Title  string
	Tone   string
}

// codeFact is one line of the table that compares the two codebases.
type codeFact struct{ Name, Old, New string }

type codeRoute struct {
	codeview.Route
	Method, Path, Tone, Icon string
	Open                     bool
}

func (s *Server) pageCode(w http.ResponseWriter, r *http.Request, c *call) error {
	m, err := s.Store.Migration(r.Context(), c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	code, err := s.Store.Code(r.Context(), m.ID)
	if errors.Is(err, store.ErrNotFound) {
		return s.renderMigration(w, r, c, 200, "code", m, "Code", codePage{})
	} else if err != nil {
		return err
	}
	v := codePage{Saved: &code, Facts: codeFacts(code.Old, code.New)}
	for _, x := range code.Routes {
		cr := codeRoute{Route: x, Tone: "warn", Icon: "warn"}
		switch x.Result {
		case "proven":
			cr.Tone, cr.Icon = "good", "check"
			v.Proven++
		case "not converted":
			cr.Tone, cr.Icon = "idle", "same"
		}
		cr.Method, cr.Path, _ = strings.Cut(x.Name, " ")
		if strings.HasPrefix(x.Name, "(") {
			cr.Method, cr.Path = "", "Any other request"
		}
		v.Routes = append(v.Routes, cr)
	}
	for i := range v.Routes { // the first with something to compare
		if len(v.Routes[i].Old) > 0 && len(v.Routes[i].New) > 0 {
			v.Routes[i].Open = true
			break
		}
	}
	v.Title, v.Tone = fmt.Sprintf("%d of %d routes are proven to behave the same", v.Proven, len(v.Routes)), "warn"
	if v.Proven == len(v.Routes) {
		v.Title, v.Tone = "Every route is proven to behave the same", "good"
	}
	return s.renderMigration(w, r, c, 200, "code", m, "Code", v)
}

func codeFacts(o, n codeview.Service) (out []codeFact) {
	add := func(name, a, b string) { out = append(out, codeFact{name, a, b}) }
	lang := func(s codeview.Service) string {
		if s.Framework != "" {
			return s.Language + ", " + s.Framework
		}
		return s.Language
	}
	add("Language", lang(o), lang(n))
	add("Lines of code", num(o.Lines), num(n.Lines))
	add("Files", num(o.Files), num(n.Files))
	add("Packages used", num(o.Dependencies), num(n.Dependencies))
	if o.PerSecond > 0 && n.PerSecond > 0 {
		add("Requests per second", num(int(o.PerSecond)), num(int(n.PerSecond)))
		add("95% faster than", fmt.Sprintf("%.1f ms", o.P95), fmt.Sprintf("%.1f ms", n.P95))
		add("Most memory used", fmt.Sprintf("%d MB", o.Memory>>20), fmt.Sprintf("%d MB", n.Memory>>20))
	}
	return out
}
