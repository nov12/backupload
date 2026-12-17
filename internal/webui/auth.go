//go:build webui

package webui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	sessionCookie = "backupload_session"
	csrfField     = "csrf_token"
	maxSessions   = 64

	// After loginMaxFailures failed logins from one IP within loginWindow,
	// further attempts from it are refused until the window has passed.
	loginMaxFailures = 5
	loginWindow      = 15 * time.Minute
)

// HashPassword returns the bcrypt hash stored in webui.password_hash.
func HashPassword(password string) (string, error) {
	if err := CheckPasswordPolicy(password); err != nil {
		return "", err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// CheckPasswordPolicy enforces bcrypt's limits and a minimum length.
func CheckPasswordPolicy(password string) error {
	switch {
	case len([]rune(password)) < 8:
		return errors.New("password must be at least 8 characters")
	case len(password) > 72:
		return errors.New("password must be at most 72 bytes (bcrypt limit)")
	}
	return nil
}

// session is one logged-in browser.
type session struct {
	user    string
	csrf    string
	expires time.Time
}

// sessionStore maps SHA-256(cookie token) to sessions, so raw tokens are
// never kept: not in memory and not in the restart handoff (see handoff.go).
type sessionStore struct {
	mu       sync.Mutex
	ttl      time.Duration
	sessions map[string]*session
	now      func() time.Time
}

func tokenKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newSessionStore(ttl time.Duration) *sessionStore {
	return &sessionStore{ttl: ttl, sessions: map[string]*session{}, now: time.Now}
}

func (store *sessionStore) create(user string) (string, *session) {
	store.mu.Lock()
	defer store.mu.Unlock()
	now := store.now()
	for key, sess := range store.sessions {
		if now.After(sess.expires) {
			delete(store.sessions, key)
		}
	}
	// Bound memory: drop the session closest to expiry.
	for len(store.sessions) >= maxSessions {
		var oldest string
		for key, sess := range store.sessions {
			if oldest == "" || sess.expires.Before(store.sessions[oldest].expires) {
				oldest = key
			}
		}
		delete(store.sessions, oldest)
	}
	token := randomToken()
	sess := &session{user: user, csrf: randomToken(), expires: now.Add(store.ttl)}
	store.sessions[tokenKey(token)] = sess
	return token, sess
}

func (store *sessionStore) get(token string) *session {
	if token == "" {
		return nil
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	key := tokenKey(token)
	sess, ok := store.sessions[key]
	if !ok {
		return nil
	}
	if store.now().After(sess.expires) {
		delete(store.sessions, key)
		return nil
	}
	return sess
}

func (store *sessionStore) remove(token string) {
	store.mu.Lock()
	defer store.mu.Unlock()
	delete(store.sessions, tokenKey(token))
}

// export returns the live sessions for the restart handoff.
func (store *sessionStore) export() []handoffSession {
	store.mu.Lock()
	defer store.mu.Unlock()
	now := store.now()
	out := make([]handoffSession, 0, len(store.sessions))
	for key, sess := range store.sessions {
		if now.Before(sess.expires) {
			out = append(out, handoffSession{Key: key, User: sess.user, CSRF: sess.csrf, Expires: sess.expires})
		}
	}
	return out
}

// restore re-creates sessions of user from a handoff; others are dropped
// (e.g. webui.username was changed before the restart).
func (store *sessionStore) restore(records []handoffSession, user string) int {
	store.mu.Lock()
	defer store.mu.Unlock()
	now := store.now()
	restored := 0
	for _, record := range records {
		if record.User != user || !now.Before(record.Expires) || len(record.Key) != sha256.Size*2 || record.CSRF == "" || len(store.sessions) >= maxSessions {
			continue
		}
		store.sessions[record.Key] = &session{user: record.User, csrf: record.CSRF, expires: record.Expires}
		restored++
	}
	return restored
}

func randomToken() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// loginLimiter throttles password guessing per client IP.
type loginLimiter struct {
	mu       sync.Mutex
	failures map[string][]time.Time
	now      func() time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{failures: map[string][]time.Time{}, now: time.Now}
}

// blockedFor returns how long ip must wait, or 0 if it may try now.
func (l *loginLimiter) blockedFor(ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := l.prune(ip)
	if len(recent) < loginMaxFailures {
		return 0
	}
	return recent[0].Add(loginWindow).Sub(l.now())
}

func (l *loginLimiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.failures) > 1024 { // bound memory under a distributed attack
		for key := range l.failures {
			if len(l.prune(key)) == 0 {
				delete(l.failures, key)
			}
		}
	}
	l.failures[ip] = append(l.prune(ip), l.now())
}

func (l *loginLimiter) reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, ip)
}

// prune drops failures older than the window; callers hold l.mu.
func (l *loginLimiter) prune(ip string) []time.Time {
	cutoff := l.now().Add(-loginWindow)
	kept := l.failures[ip][:0]
	for _, at := range l.failures[ip] {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(l.failures, ip)
		return nil
	}
	l.failures[ip] = kept
	return kept
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type sessionKey struct{}

// auth requires a valid session; state-changing requests must also carry
// the session's CSRF token.
func (s *Server) auth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := s.sessionFrom(r)
		if sess == nil {
			if strings.HasSuffix(r.URL.Path, "/output") || r.Method != http.MethodGet {
				http.Error(w, "login required", http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodPost && !validCSRF(r, sess) {
			loc := s.loc(r)
			s.renderError(w, r, http.StatusForbidden, loc.T("error.csrf.heading"), loc.T("error.csrf.message"))
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, sess)))
	})
}

// validCSRF reports whether the form carries the session's CSRF token.
func validCSRF(r *http.Request, sess *session) bool {
	token := r.PostFormValue(csrfField)
	return subtle.ConstantTimeCompare([]byte(token), []byte(sess.csrf)) == 1
}

func (s *Server) sessionFrom(r *http.Request) *session {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	return s.sessions.get(cookie.Value)
}

func currentSession(r *http.Request) *session {
	sess, _ := r.Context().Value(sessionKey{}).(*session)
	return sess
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if s.sessionFrom(r) != nil {
		http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusSeeOther)
		return
	}
	s.renderLogin(w, r, http.StatusOK, "")
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if wait := s.limiter.blockedFor(ip); wait > 0 {
		minutes := int(wait.Minutes()) + 1
		s.renderLogin(w, r, http.StatusTooManyRequests, s.loc(r).N("login.too_many", minutes))
		return
	}

	user := r.PostFormValue("username")
	password := r.PostFormValue("password")
	settings := s.opts.Settings
	userOK := subtle.ConstantTimeCompare([]byte(user), []byte(settings.Username)) == 1
	// Always run bcrypt so a wrong user name takes as long as a wrong password.
	passOK := bcrypt.CompareHashAndPassword([]byte(settings.PasswordHash), []byte(password)) == nil
	if !userOK || !passOK {
		s.limiter.fail(ip)
		s.logf("WARN", "web UI: failed login for user %q from %s", user, ip)
		s.renderLogin(w, r, http.StatusUnauthorized, s.loc(r).T("login.failed"))
		return
	}

	s.limiter.reset(ip)
	token, _ := s.sessions.create(settings.Username)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(s.sessions.ttl.Seconds()),
	})
	s.logf("INFO", "web UI: user %q logged in from %s", user, ip)
	http.Redirect(w, r, safeNext(r.PostFormValue("next")), http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.remove(cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// isHTTPS reports whether the browser reached us over HTTPS, directly or via
// a TLS-terminating reverse proxy. It only decides the cookie's Secure flag.
func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// safeNext only allows redirects to local paths (no "//host" or "/\host").
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	return next
}
