//go:build webui

package webui

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/runner"
)

// pageNames lists templates/<name>.html; each is parsed together with layout.html.
var pageNames = []string{"login", "overview", "task", "jobs", "job", "logs", "config", "error"}

// parsePages parses every page once per language, with that language's
// template functions: pages[lang][name].
func parsePages(locales map[string]*locale) (map[string]map[string]*template.Template, error) {
	pages := make(map[string]map[string]*template.Template, len(locales))
	for code, loc := range locales {
		pages[code] = make(map[string]*template.Template, len(pageNames))
		for _, name := range pageNames {
			tmpl, err := template.New(name).Funcs(templateFuncs(loc)).ParseFS(assets, "templates/layout.html", "templates/"+name+".html")
			if err != nil {
				return nil, fmt.Errorf("webui: parse template %s: %w", name, err)
			}
			pages[code][name] = tmpl
		}
	}
	// Fail at start, not on first request, if an embedded asset is missing.
	for _, asset := range []string{"static/css/app.css", "static/js/app.js", "static/img/favicon.svg", "static/img/favicon.ico"} {
		if _, err := fs.Stat(assets, asset); err != nil {
			return nil, fmt.Errorf("webui: missing asset %s", asset)
		}
	}
	return pages, nil
}

// page is the data every template receives.
type page struct {
	Title   string
	Nav     string
	User    string
	CSRF    string
	Version string
	// Lang is the page's language (<html lang>); Langs feeds the switcher.
	Lang  string
	Langs []langOption
	// Path is where forms in the layout (check for updates, language)
	// return to.
	Path string
	// Update feeds the update banner and footer; nil when logged out or
	// when update checks are off.
	Update *updateView
	Data   any
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name, title, nav string, data any) {
	s.renderPath(w, r, status, name, title, nav, "", data)
}

// renderPath is render with an explicit return path for the layout's forms;
// "" means the current URL for GET requests and "/" otherwise.
func (s *Server) renderPath(w http.ResponseWriter, r *http.Request, status int, name, title, nav, path string, data any) {
	loc := s.loc(r)
	p := page{Title: title, Nav: nav, Version: s.opts.Version, Lang: loc.code, Langs: s.langOptions(loc.code), Path: path, Data: data}
	if p.Path == "" {
		p.Path = "/"
		if r.Method == http.MethodGet {
			p.Path = r.URL.RequestURI()
		}
	}
	if sess := currentSession(r); sess != nil {
		p.User, p.CSRF = sess.user, sess.csrf
		if s.updates != nil {
			view := s.updates.view(loc)
			p.Update = &view
		}
	}
	var buf bytes.Buffer
	if err := s.pages[loc.code][name].ExecuteTemplate(&buf, "layout", p); err != nil {
		s.logf("ERROR", "web UI: render %s: %v", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Language", loc.code)
	w.Header().Set("Vary", "Accept-Language, Cookie")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

type errorData struct {
	Heading string
	Message string
}

// renderError shows an error page; heading and message are already translated.
func (s *Server) renderError(w http.ResponseWriter, r *http.Request, status int, heading, message string) {
	s.render(w, r, status, "error", heading, "", errorData{Heading: heading, Message: message})
}

type loginData struct {
	Error string
	Next  string
}

func (s *Server) renderLogin(w http.ResponseWriter, r *http.Request, status int, message string) {
	next := r.URL.Query().Get("next")
	if r.Method == http.MethodPost {
		next = r.PostFormValue("next")
	}
	next = safeNext(next)
	path := "/login"
	if next != "/" {
		path += "?next=" + url.QueryEscape(next)
	}
	s.renderPath(w, r, status, "login", s.loc(r).T("login.title"), "", path, loginData{Error: message, Next: next})
}

// templateFuncs returns the template functions for one language.
func templateFuncs(loc *locale) template.FuncMap {
	return template.FuncMap{
		"t":           loc.T,
		"th":          loc.HTML,
		"tn":          loc.N,
		"ago":         loc.ago,
		"resultText":  func(result string) string { return loc.T(resultKey(result)) },
		"jobText":     func(status string) string { return loc.T(jobStatusKey(status)) },
		"jobLabel":    loc.jobLabel,
		"fmtTime":     fmtTime,
		"bytes":       humanBytes,
		"join":        strings.Join,
		"pathEscape":  url.PathEscape,
		"shortHash":   shortHash,
		"statusClass": statusClass,
		"jobClass":    jobClass,
		"elapsed":     elapsed,
	}
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for value := n / unit; value >= unit; value /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func shortHash(hash string) string {
	if len(hash) > 16 {
		return hash[:16] + "…"
	}
	if hash == "" {
		return "—"
	}
	return hash
}

func statusClass(result string) string {
	switch result {
	case runner.ResultSuccess:
		return "ok"
	case runner.ResultFailed:
		return "bad"
	case runner.ResultInterrupted:
		return "warn"
	case resultRunning:
		return "run"
	default:
		return "muted"
	}
}

// resultKey is the translation key of a task result badge.
func resultKey(result string) string {
	switch result {
	case runner.ResultSuccess:
		return "result.success"
	case runner.ResultFailed:
		return "result.failed"
	case runner.ResultInterrupted:
		return "result.interrupted"
	case resultRunning:
		return "result.running"
	case resultUnknown:
		return "result.unknown"
	default:
		return "result.never"
	}
}

func jobClass(status string) string {
	switch status {
	case jobStatusOK:
		return "ok"
	case jobStatusFailed:
		return "bad"
	case jobStatusCancel:
		return "warn"
	default:
		return "run"
	}
}

// jobStatusKey is the translation key of a job status badge.
func jobStatusKey(status string) string {
	switch status {
	case jobStatusOK:
		return "job.status.succeeded"
	case jobStatusFailed:
		return "job.status.failed"
	case jobStatusCancel:
		return "job.status.cancelled"
	default:
		return "job.status.running"
	}
}

// elapsed renders end-start as 1h2m3s; without end (or a zero end, i.e. a
// running job) it measures up to now.
func elapsed(start time.Time, end ...time.Time) string {
	stop := time.Now()
	if len(end) > 0 && !end[0].IsZero() {
		stop = end[0]
	}
	return stop.Sub(start).Round(time.Second).String()
}
