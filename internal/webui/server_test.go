//go:build webui

package webui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/runner"
)

const testPassword = "correct-horse"

type testServer struct {
	t       *testing.T
	srv     *Server
	http    *httptest.Server
	client  *http.Client
	dir     string
	cfgPath string
}

// newTestServer serves a config with one local task "docs" and returns a
// client that keeps cookies but does not follow redirects.
func newTestServer(t *testing.T, extraTasks string, configure ...func(*Options)) *testServer {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := `
[global]
work_dir = "{dir}/work"
log_file = "{dir}/work/backupload.log"
keep_archive_mode = "latest"
output_dir = "{dir}/out"

[storage.disk]
type = "local"
root = "{dir}/dest"

[[tasks]]
name = "docs"
sources = ["{dir}/src"]
[[tasks.targets]]
storage = "disk"
` + extraTasks
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(strings.ReplaceAll(body, "{dir}", filepath.ToSlash(dir))), 0o600); err != nil {
		t.Fatal(err)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(testPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{
		ConfigPath:    cfgPath,
		Settings:      config.WebUIConfig{Listen: "127.0.0.1:0", Username: "admin", PasswordHash: string(hash)},
		Version:       "test",
		FormatSummary: func(config.Config, []config.ResolvedTask) string { return "SUMMARY-TEXT" },
		FormatPlan:    func([]config.ResolvedTask, bool) string { return "PLAN-TEXT" },
	}
	for _, apply := range configure {
		apply(&opts)
	}
	srv, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		srv.jobs.cancelRunning()
		srv.jobs.wait(10 * time.Second)
		ts.Close()
	})
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &testServer{t: t, srv: srv, http: ts, client: client, dir: dir, cfgPath: cfgPath}
}

func (ts *testServer) get(path string) (*http.Response, string) {
	ts.t.Helper()
	resp, err := ts.client.Get(ts.http.URL + path)
	if err != nil {
		ts.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func (ts *testServer) post(path string, form url.Values, header http.Header) (*http.Response, string) {
	ts.t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.http.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		ts.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for key, values := range header {
		req.Header[key] = values
	}
	resp, err := ts.client.Do(req)
	if err != nil {
		ts.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func (ts *testServer) login() {
	ts.t.Helper()
	resp, _ := ts.post("/login", url.Values{"username": {"admin"}, "password": {testPassword}}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		ts.t.Fatalf("login: status %d", resp.StatusCode)
	}
}

var csrfPattern = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

func (ts *testServer) csrf() string {
	ts.t.Helper()
	_, body := ts.get("/")
	match := csrfPattern.FindStringSubmatch(body)
	if match == nil {
		ts.t.Fatal("no csrf token on the overview page")
	}
	return match[1]
}

// waitJob polls the output endpoint until the job finishes.
func (ts *testServer) waitJob(id string) (status, output string) {
	ts.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var text strings.Builder
	offset := "0"
	for time.Now().Before(deadline) {
		resp, body := ts.get("/jobs/" + id + "/output?from=" + offset)
		if resp.StatusCode != http.StatusOK {
			ts.t.Fatalf("output: status %d", resp.StatusCode)
		}
		var data struct {
			Text     string `json:"text"`
			Next     int64  `json:"next"`
			Status   string `json:"status"`
			Finished bool   `json:"finished"`
		}
		if err := json.Unmarshal([]byte(body), &data); err != nil {
			ts.t.Fatal(err)
		}
		text.WriteString(data.Text)
		offset = jsonNumber(data.Next)
		if data.Finished {
			return data.Status, text.String()
		}
		time.Sleep(20 * time.Millisecond)
	}
	ts.t.Fatal("job did not finish")
	return "", ""
}

func jsonNumber(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestLoginRequired(t *testing.T) {
	ts := newTestServer(t, "")
	resp, _ := ts.get("/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login?next=%2F" {
		t.Fatalf("GET / without session: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := ts.get("/jobs/1/output"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("JSON endpoint must answer 401, got %d", resp.StatusCode)
	}
	if resp, _ := ts.post("/jobs", url.Values{"task": {"docs"}}, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST without session must answer 401, got %d", resp.StatusCode)
	}
}

func TestLoginLogout(t *testing.T) {
	ts := newTestServer(t, "")
	if resp, body := ts.post("/login", url.Values{"username": {"admin"}, "password": {"wrong-password"}}, nil); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "Wrong username or password") {
		t.Fatalf("wrong password: %d", resp.StatusCode)
	}
	if resp, _ := ts.post("/login", url.Values{"username": {"root"}, "password": {testPassword}}, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong user: %d", resp.StatusCode)
	}

	resp, _ := ts.post("/login", url.Values{"username": {"admin"}, "password": {testPassword}, "next": {"/config"}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/config" {
		t.Fatalf("login: %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie must be HttpOnly + SameSite=Strict: %+v", cookie)
	}
	if resp, body := ts.get("/"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "docs") {
		t.Fatalf("overview after login: %d", resp.StatusCode)
	}

	if resp, _ := ts.post("/logout", url.Values{csrfField: {ts.csrf()}}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
	if resp, _ := ts.get("/"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("session must be gone after logout, got %d", resp.StatusCode)
	}
}

func TestLoginRateLimit(t *testing.T) {
	ts := newTestServer(t, "")
	for i := 0; i < loginMaxFailures; i++ {
		ts.post("/login", url.Values{"username": {"admin"}, "password": {"wrong-password"}}, nil)
	}
	resp, body := ts.post("/login", url.Values{"username": {"admin"}, "password": {testPassword}}, nil)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "Too many failed logins") {
		t.Fatalf("expected 429 after %d failures, got %d", loginMaxFailures, resp.StatusCode)
	}
}

func TestPostNeedsCSRFToken(t *testing.T) {
	ts := newTestServer(t, "")
	ts.login()
	for _, token := range []string{"", "forged"} {
		if resp, _ := ts.post("/jobs", url.Values{"task": {"docs"}, csrfField: {token}}, nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("token %q: expected 403, got %d", token, resp.StatusCode)
		}
	}
	if len(ts.srv.jobs.list()) != 0 {
		t.Fatal("a job was started without a valid token")
	}
}

func TestCrossSitePostRejected(t *testing.T) {
	ts := newTestServer(t, "")
	form := url.Values{"username": {"admin"}, "password": {testPassword}}
	for _, header := range []http.Header{
		{"Sec-Fetch-Site": {"cross-site"}},
		{"Origin": {"https://evil.example"}},
	} {
		if resp, _ := ts.post("/login", form, header); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%v: expected 403, got %d", header, resp.StatusCode)
		}
	}
}

func TestRunJobEndToEnd(t *testing.T) {
	ts := newTestServer(t, "")
	ts.login()
	resp, _ := ts.post("/jobs", url.Values{"task": {"docs"}, "mode": {"run"}, csrfField: {ts.csrf()}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/jobs/1" {
		t.Fatalf("start: %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	status, output := ts.waitJob("1")
	if status != jobStatusOK || !strings.Contains(output, "run finished: 1 task(s) succeeded") {
		t.Fatalf("status %s, output:\n%s", status, output)
	}

	state, err := runner.NewStateStore(filepath.Join(ts.dir, "work", "state.json")).Load()
	if err != nil {
		t.Fatal(err)
	}
	if state.Tasks["docs"].LastResult != runner.ResultSuccess {
		t.Fatalf("state not updated: %+v", state.Tasks["docs"])
	}
	logData, _ := os.ReadFile(filepath.Join(ts.dir, "work", "backupload.log"))
	if !strings.Contains(string(logData), `web UI: user "admin" started run #1`) {
		t.Fatal("web-started runs must be written to global.log_file")
	}
	if _, body := ts.get("/tasks/docs"); !strings.Contains(body, "Succeeded") {
		t.Fatal("task page should show the successful result")
	}
	if _, body := ts.get("/jobs/1"); !strings.Contains(body, "run finished") {
		t.Fatal("job page should show the output")
	}
	if _, body := ts.get("/logs"); !strings.Contains(body, "run finished") {
		t.Fatal("logs page should show global.log_file")
	}
}

func TestOneJobAtATimeAndCancel(t *testing.T) {
	ts := newTestServer(t, "")
	started := make(chan struct{})
	ts.srv.jobs.run = func(ctx context.Context, _ config.Config, _ *job, _ io.Writer) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	ts.login()
	token := ts.csrf()
	ts.post("/jobs", url.Values{"task": {"docs"}, csrfField: {token}}, nil)
	<-started

	// A second click while running leads to the running job instead of a second run.
	resp, _ := ts.post("/jobs", url.Values{csrfField: {token}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/jobs/1" {
		t.Fatalf("second start: %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := ts.get("/"); !strings.Contains(body, "data-refresh-while-running") || !strings.Contains(body, "Running") {
		t.Fatal("overview should show the running job")
	}

	if resp, _ := ts.post("/jobs/1/cancel", url.Values{csrfField: {token}}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("cancel: %d", resp.StatusCode)
	}
	if status, _ := ts.waitJob("1"); status != jobStatusCancel {
		t.Fatalf("status after cancel: %s", status)
	}
	if len(ts.srv.jobs.list()) != 1 {
		t.Fatalf("expected exactly one job, got %d", len(ts.srv.jobs.list()))
	}
}

func TestStartJobValidation(t *testing.T) {
	ts := newTestServer(t, `
[[tasks]]
name = "old"
enabled = false
sources = ["{dir}/src"]
keep_archive_mode = "all"
`)
	ts.login()
	token := ts.csrf()
	for task, want := range map[string]int{"nope": http.StatusBadRequest, "old": http.StatusBadRequest} {
		if resp, _ := ts.post("/jobs", url.Values{"task": {task}, csrfField: {token}}, nil); resp.StatusCode != want {
			t.Fatalf("task %q: expected %d, got %d", task, want, resp.StatusCode)
		}
	}
}

func TestPagesRenderAndEscape(t *testing.T) {
	ts := newTestServer(t, `
[[tasks]]
name = "<script>alert(1)</script>"
sources = ["{dir}/src"]
keep_archive_mode = "all"
`)
	ts.login()
	for _, path := range []string{"/", "/tasks/docs", "/tasks/" + url.PathEscape("<script>alert(1)</script>"), "/jobs", "/logs", "/config"} {
		resp, body := ts.get(path)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
		for _, bad := range []string{"<no value>", "%!", "ZgotmplZ", "<script>alert"} {
			if strings.Contains(body, bad) {
				t.Fatalf("%s: rendered output contains %q", path, bad)
			}
		}
	}
	if _, body := ts.get("/"); !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatal("the hostile task name must be rendered, escaped")
	}
	if _, body := ts.get("/config"); !strings.Contains(body, "SUMMARY-TEXT") || !strings.Contains(body, "PLAN-TEXT") {
		t.Fatal("config page must show show/plan output")
	}
	if resp, _ := ts.get("/tasks/missing"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown task: %d", resp.StatusCode)
	}
}

func TestSyncTaskPages(t *testing.T) {
	ts := newTestServer(t, `
[[tasks]]
name = "photos"
mode = "sync"
sources = ["{dir}/src"]
[[tasks.targets]]
storage = "disk"
remote_path = "/sync/"
`)
	ts.login()
	resp, _ := ts.post("/jobs", url.Values{"csrf_token": {ts.csrf()}, "task": {"photos"}, "mode": {"run"}}, nil)
	id := strings.TrimPrefix(resp.Header.Get("Location"), "/jobs/")
	if status, output := ts.waitJob(id); status != jobStatusOK {
		t.Fatalf("job %s: %s\n%s", id, status, output)
	}
	if data, err := os.ReadFile(filepath.Join(ts.dir, "dest", "sync", "src", "a.txt")); err != nil || string(data) != "hello" {
		t.Fatalf("uploaded file: %q, %v", data, err)
	}
	if _, body := ts.get("/"); !strings.Contains(body, `<span class="badge badge-muted">Sync</span>`) {
		t.Fatalf("overview must mark sync tasks:\n%s", body)
	}
	_, body := ts.get("/tasks/photos")
	for _, want := range []string{"badge-ok", "Last upload", "1 · 5 B", "sync, every file on its own"} {
		if !strings.Contains(body, want) {
			t.Errorf("task page lacks %q", want)
		}
	}
	for _, wrong := range []string{"File name example", "Archives kept locally", "Latest archive"} {
		if strings.Contains(body, wrong) {
			t.Errorf("task page of a sync task shows %q", wrong)
		}
	}
	if _, body := ts.get("/tasks/docs"); !strings.Contains(body, "File name example") {
		t.Error("task page of an archive task must stay as it is")
	}
}

func TestBrokenConfigIsShownNotFatal(t *testing.T) {
	ts := newTestServer(t, "")
	ts.login()
	if err := os.WriteFile(ts.cfgPath, []byte("this is = not [valid toml"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp, body := ts.get("/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Cannot load the configuration file") {
		t.Fatalf("expected an error banner, got %d", resp.StatusCode)
	}
}

func TestStaticFilesAndHeaders(t *testing.T) {
	ts := newTestServer(t, "")
	for path, want := range map[string]int{
		"/static/css/app.css":     http.StatusOK,
		"/static/js/app.js":       http.StatusOK,
		"/static/img/favicon.svg": http.StatusOK,
		"/favicon.ico":            http.StatusOK,
		"/static/css/":            http.StatusNotFound, // no directory listings
		"/static/missing.js":      http.StatusNotFound,
	} {
		if resp, _ := ts.get(path); resp.StatusCode != want {
			t.Fatalf("%s: expected %d, got %d", path, want, resp.StatusCode)
		}
	}
	resp, _ := ts.get("/login")
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("missing CSP: %q", csp)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing nosniff")
	}
}

func TestSafeNext(t *testing.T) {
	cases := map[string]string{
		"/config": "/config", "": "/", "https://evil.example": "/", "//evil.example": "/", "/\\evil.example": "/", "config": "/",
	}
	for in, want := range cases {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLogBuffer(t *testing.T) {
	buf := newLogBuffer(10)
	_, _ = buf.Write([]byte("hello\n"))
	text, next, reset := buf.since(0)
	if text != "hello\n" || next != 6 || reset {
		t.Fatalf("since(0) = %q %d %v", text, next, reset)
	}
	_, _ = buf.Write([]byte("world!\n")) // 13 bytes total, only the last 10 kept
	if text, next, reset = buf.since(6); text != "world!\n" || next != 13 || reset {
		t.Fatalf("since(6) = %q %d %v", text, next, reset)
	}
	if text, _, reset = buf.since(1); !reset || text != "lo\nworld!\n" {
		t.Fatalf("since(dropped) = %q %v", text, reset)
	}
	if text, _, _ = buf.since(13); text != "" {
		t.Fatalf("since(end) = %q", text)
	}
}

func TestPasswordPolicy(t *testing.T) {
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
	if _, err := HashPassword(strings.Repeat("x", 73)); err == nil {
		t.Fatal("password over bcrypt's 72-byte limit accepted")
	}
	if err := CheckPasswordPolicy("密码要八个字符呀"); err != nil {
		t.Fatalf("8 CJK characters must be accepted: %v", err)
	}
}
