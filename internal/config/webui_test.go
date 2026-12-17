package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const webuiTask = `
[[tasks]]
name = "docs"
sources = ["./docs"]
keep_archive_mode = "all"
`

// A well-formed bcrypt hash; only its format matters to the config package.
const testBcryptHash = "$2a$04$Dq8dYI6aAhdZkVSV8vy2Q.uZpRbl8E/0bWLWKlHM4ML0F0cxMjq0a"

func TestWebUIDefaultsWithoutSection(t *testing.T) {
	cfg, err := loadString(t, webuiTask)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.WebUI.Listen != DefaultWebUIListen || cfg.WebUI.SessionTTL == nil || cfg.WebUI.SessionTTL.Duration != DefaultWebUISessionTTL {
		t.Fatalf("defaults not applied: %+v", cfg.WebUI)
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("no [webui] section must not warn: %v", cfg.Warnings)
	}
	if err := cfg.WebUI.ServeError(); err == nil || !strings.Contains(err.Error(), "hash-password") {
		t.Fatalf("serve without credentials must explain how to set them, got %v", err)
	}
}

func TestWebUIValidSection(t *testing.T) {
	t.Setenv("BACKUPLOAD_TEST_HASH", testBcryptHash)
	cfg, err := loadString(t, webuiTask+`
[webui]
listen = "0.0.0.0:9000"
username = "admin"
password_hash = "${BACKUPLOAD_TEST_HASH}"
session_ttl = "2h"
`)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := cfg.WebUI.ServeError(); err != nil {
		t.Fatalf("valid section rejected: %v", err)
	}
	if cfg.WebUI.PasswordHash != testBcryptHash || cfg.WebUI.SessionTTL.Duration.Hours() != 2 {
		t.Fatalf("unexpected values: %+v", cfg.WebUI)
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", cfg.Warnings)
	}
}

// A broken [webui] section must never stop CLI commands (cron backups):
// Load succeeds with warnings, only serve refuses to start.
func TestWebUIProblemsAreWarningsNotErrors(t *testing.T) {
	cases := map[string]struct {
		section string
		want    string
	}{
		"plain password":  {`password_hash = "hunter22"`, "not a bcrypt hash"},
		"bad listen":      {`listen = "8080"`, "host:port"},
		"tls half set":    {`tls_cert_file = "/etc/cert.pem"`, "set together"},
		"bad ttl":         {`session_ttl = "0"`, "positive"},
		"missing secret":  {`password_hash_file = "/nonexistent/backupload-hash"`, "password_hash_file"},
		"unset env":       {`password_hash = "${BACKUPLOAD_TEST_UNSET_VAR}"`, "BACKUPLOAD_TEST_UNSET_VAR"},
		"value plus file": {"password_hash = \"" + testBcryptHash + "\"\npassword_hash_file = \"/x\"", "not both"},
	}
	for name, tc := range cases {
		cfg, err := loadString(t, webuiTask+"\n[webui]\nusername = \"admin\"\n"+tc.section+"\n")
		if err != nil {
			t.Fatalf("%s: Load must not fail: %v", name, err)
		}
		if !strings.Contains(strings.Join(cfg.Warnings, "\n"), tc.want) {
			t.Fatalf("%s: expected warning containing %q, got %v", name, tc.want, cfg.Warnings)
		}
		if err := cfg.WebUI.ServeError(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: serve must refuse with %q, got %v", name, tc.want, err)
		}
	}
}

func TestWebUIPasswordHashFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hash")
	if err := os.WriteFile(path, []byte(testBcryptHash+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadString(t, webuiTask+"\n[webui]\nusername = \"admin\"\npassword_hash_file = \""+filepath.ToSlash(path)+"\"\n")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := cfg.WebUI.ServeError(); err != nil || cfg.WebUI.PasswordHash != testBcryptHash {
		t.Fatalf("hash file not used: err=%v hash=%q", err, cfg.WebUI.PasswordHash)
	}
}

func TestWebUITLSEnabled(t *testing.T) {
	if (WebUIConfig{TLSCertFile: "c"}).TLSEnabled() {
		t.Fatal("TLS needs both files")
	}
	if !(WebUIConfig{TLSCertFile: "c", TLSKeyFile: "k"}).TLSEnabled() {
		t.Fatal("TLS with both files must be enabled")
	}
}
