//go:build webui

package webui

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/runner"
	"github.com/nov12/backupload/internal/selfupdate"
)

func testLocales(t *testing.T) map[string]*locale {
	t.Helper()
	locales, err := loadLocales()
	if err != nil {
		t.Fatal(err)
	}
	return locales
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

var verbPattern = regexp.MustCompile(`%(\[\d+\])?[a-z]`)

func TestLocalesHaveTheSameKeysAndVerbs(t *testing.T) {
	locales := testLocales(t)
	base := locales[defaultLang]
	for _, code := range supportedLangs {
		loc := locales[code]
		for _, key := range sortedKeys(base.messages) {
			if _, ok := loc.messages[key]; !ok {
				t.Errorf("%s is missing %q", code, key)
			}
		}
		for _, key := range sortedKeys(loc.messages) {
			if _, ok := base.messages[key]; !ok {
				t.Errorf("%s has %q, which %s does not", code, key, defaultLang)
			}
		}
		for key, message := range loc.messages {
			got := verbPattern.FindAllString(strings.ReplaceAll(message, "%%", ""), -1)
			want := verbPattern.FindAllString(strings.ReplaceAll(base.messages[key], "%%", ""), -1)
			sort.Strings(got)
			sort.Strings(want)
			if strings.Join(got, " ") != strings.Join(want, " ") {
				t.Errorf("%s %q has verbs %v, %s has %v", code, key, got, defaultLang, want)
			}
			if strings.TrimSpace(message) == "" {
				t.Errorf("%s %q is empty", code, key)
			}
		}
	}
	for _, key := range sortedKeys(base.messages) {
		if strings.ContainsFunc(base.messages[key], isHan) {
			t.Errorf("English %q contains Chinese: %q", key, base.messages[key])
		}
	}
}

// Translations may only use <strong> and <code>; they are inserted as HTML by th.
func TestTranslationMarkupIsLimited(t *testing.T) {
	allowed := strings.NewReplacer("<strong>", "", "</strong>", "", "<code>", "", "</code>", "")
	for code, loc := range testLocales(t) {
		for key, message := range loc.messages {
			if rest := allowed.Replace(message); strings.ContainsAny(rest, "<>&") {
				t.Errorf("%s %q contains markup other than <strong>/<code>: %q", code, key, message)
			}
		}
	}
}

func isHan(r rune) bool { return unicode.Is(unicode.Han, r) }

// All visible text must come from the translation tables.
func TestNoHardcodedChinese(t *testing.T) {
	var files []string
	_ = fs.WalkDir(assets, "templates", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	files = append(files, "static/js/app.js", "static/css/app.css")
	for _, name := range files {
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsFunc(string(data), isHan) {
			t.Errorf("%s contains Chinese text; move it into locales/*.json", name)
		}
	}
	sources, _ := filepath.Glob("*.go")
	for _, name := range sources {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsFunc(string(data), isHan) {
			t.Errorf("%s contains Chinese text; move it into locales/*.json", name)
		}
	}
}

var (
	// {{t "key"}}, (th "key" ...), {{tn "key" n}} in templates.
	templateKeyPattern = regexp.MustCompile(`[({]-?\s*(t|th|tn)\s+"([^"]+)"`)
	// loc.T("key"), .N("key", n), .HTML("key") in Go code.
	goCallPattern = regexp.MustCompile(`\.(T|N|HTML)\("([^"]+)"`)
	// Any Go string literal that looks like a key, e.g. returned by resultKey.
	goLiteralPattern = regexp.MustCompile(`"([a-z]+(?:\.[a-z_]+)+)"`)
)

// Every key the code uses exists, every key in the tables is used, and keys
// with markup are only used through th.
func TestTranslationKeysAreUsedAndExist(t *testing.T) {
	messages := testLocales(t)[defaultLang].messages
	namespaces := map[string]bool{}
	for key := range messages {
		namespace, _, _ := strings.Cut(key, ".")
		namespaces[namespace] = true
	}
	used := map[string]bool{}
	use := func(where, kind, key string) {
		if kind == "tn" || kind == "N" {
			for _, form := range []string{".one", ".other"} {
				if _, ok := messages[key+form]; !ok {
					t.Errorf("%s: %q has no %s form", where, key, form)
				}
				used[key+form] = true
			}
			return
		}
		if _, ok := messages[key]; !ok {
			t.Errorf("%s: unknown translation key %q", where, key)
		}
		if kind == "t" && strings.Contains(messages[key], "<") {
			t.Errorf("%s: %q contains markup; use th instead of t", where, key)
		}
		used[key] = true
	}

	_ = fs.WalkDir(assets, "templates", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, _ := fs.ReadFile(assets, path)
		for _, m := range templateKeyPattern.FindAllStringSubmatch(string(data), -1) {
			use(path, m[1], m[2])
		}
		return nil
	})
	sources, _ := filepath.Glob("*.go")
	for _, name := range sources {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, _ := os.ReadFile(name)
		for _, m := range goCallPattern.FindAllStringSubmatch(string(data), -1) {
			use(name, m[1], m[2])
		}
		for _, m := range goLiteralPattern.FindAllStringSubmatch(string(data), -1) {
			if namespace, _, _ := strings.Cut(m[1], "."); namespaces[namespace] && !used[m[1]] {
				if _, plural := messages[m[1]+".one"]; plural {
					use(name, "N", m[1])
				} else {
					use(name, "literal", m[1])
				}
			}
		}
	}
	for _, key := range sortedKeys(messages) {
		if !used[key] {
			t.Errorf("translation key %q is never used", key)
		}
	}
}

func TestMatchAcceptLanguage(t *testing.T) {
	cases := map[string]string{
		"":                                  langEnglish,
		"en":                                langEnglish,
		"en-US,en;q=0.9":                    langEnglish,
		"zh":                                langChinese,
		"zh-CN":                             langChinese,
		"zh-TW":                             langChinese,
		"zh-Hans":                           langChinese,
		"zh-Hant-HK":                        langChinese,
		"zh_CN":                             langChinese,
		"ZH-cn":                             langChinese,
		"fr":                                langEnglish,
		"fr-FR,de;q=0.8":                    langEnglish,
		"fr,zh;q=0.8,en;q=0.5":              langChinese,
		"en-US;q=0.5, zh-CN":                langChinese,
		"zh-CN;q=0.5, en-US":                langEnglish,
		"en-US;q=0.5, zh-CN;q=0.7":          langChinese,
		"zh-CN;q=0, en":                     langEnglish,
		"zh;q=bogus, en;q=0.1":              langEnglish,
		"zh;q=2, en;q=0.1":                  langEnglish,
		"de;q=0.9, *;q=0.5":                 langEnglish,
		"zh-CN, en":                         langChinese,
		"  zh-TW ; q = 0.9 , en ; q = 0.8 ": langChinese,
		",,;q=1,":                           langEnglish,
	}
	for header, want := range cases {
		if got := matchAcceptLanguage(header); got != want {
			t.Errorf("matchAcceptLanguage(%q) = %q, want %q", header, got, want)
		}
	}
}

func TestPluralsAndAgo(t *testing.T) {
	locales := testLocales(t)
	en, zh := locales[langEnglish], locales[langChinese]
	cases := []struct {
		loc  *locale
		d    time.Duration
		want string
	}{
		{en, 10 * time.Second, "just now"},
		{en, 61 * time.Second, "1 minute ago"},
		{en, 5 * time.Minute, "5 minutes ago"},
		{en, 1 * time.Hour, "1 hour ago"},
		{en, 49 * time.Hour, "2 days ago"},
		{zh, 10 * time.Second, "刚刚"},
		{zh, 5 * time.Minute, "5 分钟前"},
	}
	for _, tc := range cases {
		if got := tc.loc.ago(time.Now().Add(-tc.d)); got != tc.want {
			t.Errorf("%s ago(%v) = %q, want %q", tc.loc.code, tc.d, got, tc.want)
		}
	}
	if got := en.N("login.too_many", 1); !strings.Contains(got, "1 minute.") {
		t.Errorf("singular: %q", got)
	}
	if got := en.T("no.such.key"); !strings.HasPrefix(got, missingPrefix) {
		t.Errorf("a missing key must be visible: %q", got)
	}
	if got := string(en.HTML("update.available", "<b>x</b>", "1&2")); !strings.Contains(got, "<strong>&lt;b&gt;x&lt;/b&gt;</strong>") || !strings.Contains(got, "1&amp;2") {
		t.Errorf("HTML must escape its arguments: %q", got)
	}
}

// ---------- language selection over HTTP ----------

func (ts *testServer) do(method, path string, form url.Values, header http.Header) (*http.Response, string) {
	ts.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, ts.http.URL+path, body)
	if err != nil {
		ts.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for key, values := range header {
		req.Header[key] = values
	}
	resp, err := ts.client.Do(req)
	if err != nil {
		ts.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp, string(data)
}

func acceptLanguage(value string) http.Header { return http.Header{"Accept-Language": {value}} }

func langCookieOf(resp *http.Response) *http.Cookie {
	for _, cookie := range resp.Cookies() {
		if cookie.Name == langCookie {
			return cookie
		}
	}
	return nil
}

func TestLanguageFromHeaderAndDefault(t *testing.T) {
	ts := newTestServer(t, "")
	resp, body := ts.do(http.MethodGet, "/login", nil, nil)
	if !strings.Contains(body, `<html lang="en">`) || !strings.Contains(body, ">Log in</button>") || resp.Header.Get("Content-Language") != "en" {
		t.Fatalf("default must be English, got Content-Language %q", resp.Header.Get("Content-Language"))
	}
	if vary := resp.Header.Get("Vary"); !strings.Contains(vary, "Accept-Language") || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("pages must not be cached across languages: Vary %q, Cache-Control %q", vary, resp.Header.Get("Cache-Control"))
	}
	resp, body = ts.do(http.MethodGet, "/login", nil, acceptLanguage("zh-TW,zh;q=0.9,en;q=0.5"))
	if !strings.Contains(body, `<html lang="zh-CN">`) || !strings.Contains(body, ">登录</button>") || resp.Header.Get("Content-Language") != "zh-CN" {
		t.Fatal("Accept-Language zh-TW must give the Chinese page")
	}
	// The switcher offers both languages in their own names and returns to this page.
	if !strings.Contains(body, `value="en" lang="en">English</button>`) || !strings.Contains(body, `aria-pressed="true" disabled>简体中文</button>`) ||
		!strings.Contains(body, `<input type="hidden" name="next" value="/login">`) {
		t.Fatalf("login page language switcher missing or wrong:\n%s", body)
	}
}

func TestLanguageCookieBeatsHeader(t *testing.T) {
	ts := newTestServer(t, "")
	resp, _ := ts.do(http.MethodPost, "/lang", url.Values{"lang": {"zh-cn"}, "next": {"/login?next=%2Fconfig"}}, acceptLanguage("en-US"))
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login?next=%2Fconfig" {
		t.Fatalf("switch: %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	cookie := langCookieOf(resp)
	if cookie == nil || cookie.Value != langChinese || cookie.SameSite != http.SameSiteStrictMode || !cookie.HttpOnly || cookie.Path != "/" || cookie.MaxAge <= 0 {
		t.Fatalf("language cookie: %+v", cookie)
	}
	if _, body := ts.do(http.MethodGet, "/login", nil, acceptLanguage("en-US")); !strings.Contains(body, `<html lang="zh-CN">`) {
		t.Fatal("the cookie must win over Accept-Language")
	}
	ts.do(http.MethodPost, "/lang", url.Values{"lang": {"en"}}, nil)
	if _, body := ts.do(http.MethodGet, "/login", nil, acceptLanguage("zh-CN")); !strings.Contains(body, `<html lang="en">`) {
		t.Fatal("switching back to English must win over a Chinese Accept-Language")
	}
	// A garbage cookie is ignored.
	ts.client.Jar.SetCookies(mustURL(t, ts.http.URL), []*http.Cookie{{Name: langCookie, Value: "klingon", Path: "/"}})
	if _, body := ts.do(http.MethodGet, "/login", nil, acceptLanguage("zh")); !strings.Contains(body, `<html lang="zh-CN">`) {
		t.Fatal("an unknown cookie value must fall back to Accept-Language")
	}
}

func TestSetLanguageIsSafe(t *testing.T) {
	ts := newTestServer(t, "")
	for _, next := range []string{"https://evil.example/", "//evil.example", "/\\evil.example", "config"} {
		resp, _ := ts.do(http.MethodPost, "/lang", url.Values{"lang": {"en"}, "next": {next}}, nil)
		if resp.Header.Get("Location") != "/" {
			t.Fatalf("next %q redirected to %q", next, resp.Header.Get("Location"))
		}
	}
	if resp, _ := ts.do(http.MethodPost, "/lang", url.Values{"lang": {"fr"}}, nil); resp.StatusCode != http.StatusBadRequest || langCookieOf(resp) != nil {
		t.Fatalf("unsupported language: %d", resp.StatusCode)
	}
	if resp, _ := ts.do(http.MethodPost, "/lang", url.Values{"lang": {"zh-CN"}}, http.Header{"Sec-Fetch-Site": {"cross-site"}}); resp.StatusCode != http.StatusForbidden || langCookieOf(resp) != nil {
		t.Fatalf("cross-site switch: %d", resp.StatusCode)
	}
	if resp, _ := ts.do(http.MethodGet, "/lang?lang=zh-CN", nil, nil); resp.StatusCode != http.StatusNotFound || langCookieOf(resp) != nil {
		t.Fatalf("GET must not switch the language: %d", resp.StatusCode)
	}

	// Logged in, the session's CSRF token is required as for every other form.
	ts.login()
	if resp, _ := ts.do(http.MethodPost, "/lang", url.Values{"lang": {"zh-CN"}}, nil); resp.StatusCode != http.StatusForbidden || langCookieOf(resp) != nil {
		t.Fatalf("logged-in switch without CSRF token: %d", resp.StatusCode)
	}
	resp, _ := ts.do(http.MethodPost, "/lang", url.Values{"lang": {"zh-CN"}, "next": {"/tasks/docs"}, csrfField: {ts.csrf()}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/tasks/docs" || langCookieOf(resp) == nil {
		t.Fatalf("logged-in switch: %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, body := ts.get("/tasks/docs")
	if !strings.Contains(body, `<html lang="zh-CN">`) || !strings.Contains(body, `name="next" value="/tasks/docs"`) {
		t.Fatal("after switching, pages are Chinese and the switcher returns to the current page")
	}
}

// Every page renders completely in every language: no missing keys and no
// formatting mistakes.
func TestAllPagesTranslated(t *testing.T) {
	ts := newTestServer(t, `
[[tasks]]
name = "off"
enabled = false
sources = ["{dir}/src"]
keep_archive_mode = "none"
[[tasks.targets]]
storage = "disk"
`)
	ts.srv.jobs.run = func(context.Context, config.Config, *job, io.Writer) error { return errors.New("boom") }
	ts.login()
	ts.post("/jobs", url.Values{"task": {"docs"}, "mode": {"pending"}, csrfField: {ts.csrf()}}, nil)
	ts.waitJob("1")

	source := &fakeSource{release: release("v0.2.0"), blocked: selfupdate.ErrNotWritable}
	ts.srv.updates = newUpdater(source, "0.1.0")
	_ = ts.srv.updates.check(context.Background())

	pages := []string{"/", "/tasks/docs", "/tasks/off", "/jobs", "/jobs/1", "/logs", "/config", "/nope", "/tasks/nope", "/jobs/99"}
	for _, code := range supportedLangs {
		header := http.Header{"Cookie": {langCookie + "=" + code}}
		for _, path := range pages {
			_, body := ts.do(http.MethodGet, path, nil, header)
			for _, bad := range []string{missingPrefix, "%!", "<no value>"} {
				if strings.Contains(body, bad) {
					t.Errorf("%s %s contains %q", code, path, bad)
				}
			}
			if !strings.Contains(body, `<html lang="`+code+`">`) {
				t.Errorf("%s %s: wrong <html lang>", code, path)
			}
			if code == langEnglish && strings.ContainsFunc(stripLangSwitch(body), isHan) {
				t.Errorf("English %s contains Chinese", path)
			}
		}
	}
	_, body := ts.do(http.MethodGet, "/", nil, http.Header{"Cookie": {langCookie + "=zh-CN"}})
	for _, want := range []string{"概览", "无法在线升级：程序所在目录不可写", "发现新版本 <strong>v0.2.0</strong>（当前 0.1.0）", "检查更新", "失败"} {
		if !strings.Contains(body, want) {
			t.Errorf("Chinese overview is missing %q", want)
		}
	}
	// Every result and job status has a text in every language.
	for _, loc := range testLocales(t) {
		for _, result := range []string{runner.ResultSuccess, runner.ResultFailed, runner.ResultInterrupted, resultRunning, resultUnknown, resultNever} {
			if text := loc.T(resultKey(result)); strings.HasPrefix(text, missingPrefix) {
				t.Errorf("%s: no text for result %q", loc.code, result)
			}
		}
		for _, status := range []string{jobStatusRun, jobStatusOK, jobStatusFailed, jobStatusCancel} {
			if text := loc.T(jobStatusKey(status)); strings.HasPrefix(text, missingPrefix) {
				t.Errorf("%s: no text for job status %q", loc.code, status)
			}
		}
	}
}

// stripLangSwitch drops the switcher's "简体中文" button, the one Chinese
// text an English page is meant to contain.
func stripLangSwitch(body string) string {
	return strings.ReplaceAll(body, ">简体中文</button>", "></button>")
}

// The upgrade progress and the slow-restart text follow the language; the
// JavaScript gets the latter from the page.
func TestUpdateTextsFollowLanguage(t *testing.T) {
	ts := newTestServer(t, "")
	gate := make(chan struct{})
	defer close(gate)
	withUpdates(t, ts, &fakeSource{release: release("v0.2.0"), gate: gate})
	ts.login()
	ts.startUpgrade("v0.2.0")
	waitFor(t, "the download to reach 50%", func() bool { return strings.Contains(ts.updateStatus().Text, "50%") })

	zh := http.Header{"Cookie": {langCookie + "=zh-CN"}}
	_, status := ts.do(http.MethodGet, "/update/status", nil, zh)
	if !strings.Contains(status, "正在下载 v0.2.0… 50%") {
		t.Fatalf("Chinese status: %s", status)
	}
	resp, body := ts.do(http.MethodGet, "/", nil, zh)
	if !strings.Contains(body, `data-update-slow="重启时间过长`) || !strings.Contains(resp.Header.Get("Vary"), "Accept-Language") {
		t.Fatal("the slow-restart text must come translated from the page")
	}
	_, body = ts.get("/")
	if !strings.Contains(body, `data-update-slow="The restart is taking too long`) {
		t.Fatal("English slow-restart text missing")
	}
}

// Log lines stay English whatever the browser's language.
func TestLogLinesStayEnglish(t *testing.T) {
	ts := newTestServer(t, "")
	ts.srv.jobs.run = func(context.Context, config.Config, *job, io.Writer) error { return nil }
	ts.login()
	zh := http.Header{"Cookie": {langCookie + "=zh-CN"}}
	ts.do(http.MethodPost, "/jobs", url.Values{"task": {"docs"}, "mode": {"pending"}, csrfField: {ts.csrf()}}, zh)
	ts.waitJob("1")
	_, output := ts.do(http.MethodGet, "/jobs/1/output?from=0", nil, zh)
	if !strings.Contains(output, `started run #1: task docs (re-upload only)`) {
		t.Fatalf("job log line: %s", output)
	}
	if _, body := ts.do(http.MethodGet, "/jobs", nil, zh); !strings.Contains(body, "任务 docs（只补传）") {
		t.Fatal("the page shows the translated label")
	}
}
