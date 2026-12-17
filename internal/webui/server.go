//go:build webui

// Package webui serves the optional web management UI (`backupload serve`).
//
// It is compiled only with `-tags webui`, so the CLI-only build stays small.
// The UI never edits config.toml: it re-reads the file on every request,
// shows task state, and starts runs in-process through the same runner (and
// the same work_dir lock) as `backupload run`, so it cannot overlap a cron run.
package webui

import (
	"context"
	"crypto/tls"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/selfupdate"
)

//go:embed templates static locales
var assets embed.FS

// Options configures a Server.
type Options struct {
	// ConfigPath is re-read on every request, so edits apply without restart.
	ConfigPath string
	// Settings holds listen/auth settings; they are read once at start.
	Settings config.WebUIConfig
	Version  string
	// Log receives server messages and a copy of every run's output (e.g. stdout for journald).
	Log io.Writer
	// FormatSummary / FormatPlan render the same text as `show` and `plan -a`.
	FormatSummary func(config.Config, []config.ResolvedTask) string
	FormatPlan    func([]config.ResolvedTask, bool) string
	// Handoff is the state passed on by the process that upgraded and
	// restarted into this one (see ReadHandoff); nil on a normal start.
	Handoff *Handoff
}

// RestartRequest is returned by ListenAndServe after an upgrade has been
// installed. The caller re-executes Executable with HandoffEnv=Handoff set
// (Handoff may be empty if it could not be written).
type RestartRequest struct {
	Executable string
	Handoff    string
}

func (r *RestartRequest) Error() string {
	return "web UI restart requested to run the upgraded binary " + r.Executable
}

// Server is the web UI HTTP server.
type Server struct {
	opts     Options
	locales  map[string]*locale                       // by language code
	pages    map[string]map[string]*template.Template // by language, then page
	sessions *sessionStore
	limiter  *loginLimiter
	jobs     *jobManager
	updates  *updater // nil when webui.check_update = false
	handler  http.Handler
	now      func() time.Time

	// lifetime ends when the server stops; it bounds update checks and downloads.
	lifetime     context.Context
	stopLifetime context.CancelFunc
	// restartCh is closed once an upgrade is installed.
	restartCh   chan struct{}
	restartOnce sync.Once
}

// New validates the options and prepares templates and routes.
func New(opts Options) (*Server, error) {
	if err := opts.Settings.ServeError(); err != nil {
		return nil, err
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	if opts.FormatSummary == nil || opts.FormatPlan == nil {
		return nil, errors.New("webui: FormatSummary and FormatPlan are required")
	}
	locales, err := loadLocales()
	if err != nil {
		return nil, err
	}
	pages, err := parsePages(locales)
	if err != nil {
		return nil, err
	}
	ttl := config.DefaultWebUISessionTTL
	if opts.Settings.SessionTTL != nil && opts.Settings.SessionTTL.Duration > 0 {
		ttl = opts.Settings.SessionTTL.Duration
	}

	s := &Server{
		opts:      opts,
		locales:   locales,
		pages:     pages,
		sessions:  newSessionStore(ttl),
		limiter:   newLoginLimiter(),
		jobs:      newJobManager(opts.Log),
		now:       time.Now,
		restartCh: make(chan struct{}),
	}
	s.lifetime, s.stopLifetime = context.WithCancel(context.Background())
	if opts.Settings.UpdateCheckEnabled() {
		s.updates = newUpdater(newGitHubSource(), opts.Version)
	}
	if h := opts.Handoff; h != nil {
		kept := s.sessions.restore(h.Sessions, opts.Settings.Username)
		if s.updates != nil {
			s.updates.noteUpgraded(h.From)
		}
		s.logf("INFO", "web UI: upgraded from %s to %s; %d login session(s) kept", h.From, opts.Version, kept)
	}
	s.handler = s.routes()
	return s, nil
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) routes() http.Handler {
	static, _ := fs.Sub(assets, "static")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /static/{path...}", func(w http.ResponseWriter, r *http.Request) {
		serveStatic(w, r, static, r.PathValue("path"))
	})
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		serveStatic(w, r, static, "img/favicon.ico")
	})

	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.Handle("POST /logout", s.auth(s.handleLogout))
	mux.HandleFunc("POST /lang", s.handleSetLanguage)

	mux.Handle("GET /{$}", s.auth(s.handleOverview))
	mux.Handle("GET /tasks/{name}", s.auth(s.handleTask))
	mux.Handle("GET /jobs", s.auth(s.handleJobs))
	mux.Handle("POST /jobs", s.auth(s.handleStartJob))
	mux.Handle("GET /jobs/{id}", s.auth(s.handleJob))
	mux.Handle("GET /jobs/{id}/output", s.auth(s.handleJobOutput))
	mux.Handle("POST /jobs/{id}/cancel", s.auth(s.handleCancelJob))
	mux.Handle("GET /logs", s.auth(s.handleLogs))
	mux.Handle("GET /config", s.auth(s.handleConfig))
	mux.Handle("GET /update/status", s.auth(s.handleUpdateStatus))
	mux.Handle("POST /update/check", s.auth(s.handleCheckUpdate))
	mux.Handle("POST /update", s.auth(s.handleStartUpdate))
	mux.HandleFunc("/", s.handleNotFound)

	// Rejects cross-site POSTs using Sec-Fetch-Site / Origin; the per-session
	// CSRF token checked in auth() is a second, independent layer.
	csrf := http.NewCrossOriginProtection()
	return securityHeaders(csrf.Handler(withLang(mux)))
}

// ListenAndServe serves until ctx is cancelled, then cancels a running job,
// waits for it to save its state and shuts down. After an upgrade has been
// installed it shuts down the same way and returns a *RestartRequest.
func (s *Server) ListenAndServe(ctx context.Context) error {
	defer s.stopLifetime()
	settings := s.opts.Settings
	listener, err := net.Listen("tcp", settings.Listen)
	if err != nil {
		return fmt.Errorf("web UI listen on %s: %w", settings.Listen, err)
	}

	server := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
	}

	scheme := "http"
	if settings.TLSEnabled() {
		scheme = "https"
	}
	s.logf("INFO", "web UI listening on %s://%s (config %s)", scheme, listener.Addr(), s.opts.ConfigPath)
	if s.updates != nil {
		s.logf("INFO", "web UI: checking github.com/%s for new releases every %s (webui.check_update = false turns this off)", selfupdate.DefaultRepo, updateCheckInterval)
		go s.updates.loop(s.lifetime, s.logf)
	}

	serveErr := make(chan error, 1)
	go func() {
		if settings.TLSEnabled() {
			serveErr <- server.ServeTLS(listener, settings.TLSCertFile, settings.TLSKeyFile)
		} else {
			serveErr <- server.Serve(listener)
		}
	}()

	restart := false
	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	case <-s.restartCh:
		restart = true
	}

	s.logf("INFO", "web UI shutting down")
	if s.jobs.cancelRunning() {
		s.logf("INFO", "waiting for the running job to stop and save state")
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	if !s.jobs.wait(2 * time.Minute) {
		return errors.New("web UI: running job did not stop within 2 minutes")
	}
	if !restart {
		return nil
	}
	request := &RestartRequest{Executable: s.updates.source.executable()}
	handoff, err := writeHandoff(Handoff{From: s.opts.Version, Sessions: s.sessions.export()})
	if err != nil {
		s.logf("WARN", "web UI: cannot keep login sessions across the restart: %v", err)
	}
	request.Handoff = handoff
	return request
}

func (s *Server) logf(level, format string, args ...any) {
	_, _ = fmt.Fprintf(s.opts.Log, "%s [%s] %s\n", time.Now().Format("2006/01/02 15:04:05"), level, fmt.Sprintf(format, args...))
}

// securityHeaders sets a strict CSP and related headers on every response.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; "+
			"connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// serveStatic serves one embedded file (never a directory listing). Browsers
// may cache it; templates add ?v=<version> so an upgrade busts the cache.
func serveStatic(w http.ResponseWriter, r *http.Request, static fs.FS, name string) {
	info, err := fs.Stat(static, name)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFileFS(w, r, static, name)
}
