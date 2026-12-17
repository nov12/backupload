//go:build webui

package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Languages the web UI is translated into. Each has locales/<code>.json; the
// tables must have exactly the same keys (enforced by tests).
const (
	langEnglish = "en"
	langChinese = "zh-CN"

	// defaultLang is used when neither the cookie nor Accept-Language matches.
	defaultLang = langEnglish

	// langCookie remembers a language picked with the switcher. It holds
	// only the language code.
	langCookie    = "backupload_lang"
	langCookieAge = 365 * 24 * time.Hour
)

// supportedLangs is the order of the language switcher.
var supportedLangs = []string{langEnglish, langChinese}

// missingPrefix marks a key that has no translation, so tests can find it.
const missingPrefix = "!missing:"

// locale is the translation table of one language.
type locale struct {
	code     string
	messages map[string]string
}

func loadLocales() (map[string]*locale, error) {
	locales := make(map[string]*locale, len(supportedLangs))
	for _, code := range supportedLangs {
		data, err := fs.ReadFile(assets, "locales/"+code+".json")
		if err != nil {
			return nil, fmt.Errorf("webui: read locale %s: %w", code, err)
		}
		messages := map[string]string{}
		if err := json.Unmarshal(data, &messages); err != nil {
			return nil, fmt.Errorf("webui: parse locale %s: %w", code, err)
		}
		locales[code] = &locale{code: code, messages: messages}
	}
	return locales, nil
}

// T returns the translation of key, formatted with args like fmt.Sprintf.
func (l *locale) T(key string, args ...any) string {
	message, ok := l.messages[key]
	if !ok {
		return missingPrefix + key
	}
	if len(args) == 0 {
		return message
	}
	return fmt.Sprintf(message, args...)
}

// N picks key.one or key.other by n and passes n as the first argument.
func (l *locale) N(key string, n int, args ...any) string {
	form := ".other"
	if n == 1 {
		form = ".one"
	}
	return l.T(key+form, append([]any{n}, args...)...)
}

// HTML is T for translations that contain markup (only <strong> and <code>;
// enforced by tests). The arguments are escaped, the translation is not.
func (l *locale) HTML(key string, args ...any) template.HTML {
	escaped := make([]any, len(args))
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			escaped[i] = template.HTMLEscapeString(v)
		case fmt.Stringer:
			escaped[i] = template.HTMLEscapeString(v.String())
		default:
			escaped[i] = arg
		}
	}
	return template.HTML(l.T(key, escaped...)) // the translation is embedded and trusted
}

// ago renders how long ago t was, e.g. "5 minutes ago".
func (l *locale) ago(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return l.T("ago.now")
	case d < time.Hour:
		return l.N("ago.minutes", int(d.Minutes()))
	case d < 24*time.Hour:
		return l.N("ago.hours", int(d.Hours()))
	case d < 30*24*time.Hour:
		return l.N("ago.days", int(d.Hours()/24))
	default:
		return t.Local().Format("2006-01-02")
	}
}

// canonicalLang returns the supported code matching value exactly (ignoring case).
func canonicalLang(value string) (string, bool) {
	for _, code := range supportedLangs {
		if strings.EqualFold(value, code) {
			return code, true
		}
	}
	return "", false
}

// langForTag maps one language tag to a supported language, or "".
// Every Chinese variant (zh, zh-TW, zh-Hans, ...) gets the Chinese UI, the
// only Chinese translation there is.
func langForTag(tag string) string {
	primary, _, _ := strings.Cut(strings.ReplaceAll(tag, "_", "-"), "-")
	switch primary {
	case "en", "*":
		return langEnglish
	case "zh":
		return langChinese
	}
	return ""
}

// matchAcceptLanguage picks the supported language the browser prefers
// most (by q value, then order), or defaultLang.
func matchAcceptLanguage(header string) string {
	type candidate struct {
		tag string
		q   float64
	}
	var candidates []candidate
	for i, part := range strings.Split(header, ",") {
		if i >= 32 { // a browser sends a handful; ignore absurdly long headers
			break
		}
		fields := strings.Split(part, ";")
		tag := strings.ToLower(strings.TrimSpace(fields[0]))
		if tag == "" {
			continue
		}
		q := 1.0
		for _, param := range fields[1:] {
			name, value, _ := strings.Cut(strings.TrimSpace(param), "=")
			if strings.EqualFold(strings.TrimSpace(name), "q") {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if err != nil || parsed < 0 || parsed > 1 {
					parsed = 0
				}
				q = parsed
			}
		}
		if q > 0 {
			candidates = append(candidates, candidate{tag, q})
		}
	}
	sort.SliceStable(candidates, func(a, b int) bool { return candidates[a].q > candidates[b].q })
	for _, c := range candidates {
		if lang := langForTag(c.tag); lang != "" {
			return lang
		}
	}
	return defaultLang
}

// requestLang is the language for r: the switcher's cookie, then
// Accept-Language, then defaultLang.
func requestLang(r *http.Request) string {
	if cookie, err := r.Cookie(langCookie); err == nil {
		if code, ok := canonicalLang(cookie.Value); ok {
			return code
		}
	}
	return matchAcceptLanguage(r.Header.Get("Accept-Language"))
}

type langKey struct{}

// withLang stores the request's language in its context.
func withLang(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), langKey{}, requestLang(r))))
	})
}

// loc returns the translation table for r.
func (s *Server) loc(r *http.Request) *locale {
	code, ok := r.Context().Value(langKey{}).(string)
	if !ok {
		code = requestLang(r)
	}
	return s.locales[code]
}

// langOption is one entry of the language switcher.
type langOption struct {
	Code    string
	Name    string
	Current bool
}

func (s *Server) langOptions(current string) []langOption {
	options := make([]langOption, 0, len(supportedLangs))
	for _, code := range supportedLangs {
		options = append(options, langOption{Code: code, Name: s.locales[code].T("lang.name"), Current: code == current})
	}
	return options
}

// handleSetLanguage stores the picked language in a cookie and returns to
// the page the switcher was on. It works logged out too (login page). The
// only effect is a preference cookie; cross-site POSTs are rejected by
// CrossOriginProtection, and with a session the CSRF token is checked too.
func (s *Server) handleSetLanguage(w http.ResponseWriter, r *http.Request) {
	if sess := s.sessionFrom(r); sess != nil && !validCSRF(r, sess) {
		loc := s.loc(r)
		s.renderError(w, r, http.StatusForbidden, loc.T("error.csrf.heading"), loc.T("error.csrf.message"))
		return
	}
	code, ok := canonicalLang(r.PostFormValue("lang"))
	if !ok {
		loc := s.loc(r)
		s.renderError(w, r, http.StatusBadRequest, loc.T("error.lang.heading"), loc.T("error.lang.message"))
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     langCookie,
		Value:    code,
		Path:     "/",
		MaxAge:   int(langCookieAge.Seconds()),
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, safeNext(r.PostFormValue("next")), http.StatusSeeOther)
}
