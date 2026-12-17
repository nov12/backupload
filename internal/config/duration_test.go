package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, global string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	content := "[global]\n" + global + `

[storage.local_store]
type = "local"
remote_path = "./backup"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "local_store"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestTimeoutDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := Load(writeConfig(t, ""))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := cfg.Global.ConnectTimeout.Duration; got != DefaultConnectTimeout {
		t.Fatalf("connect_timeout default = %s", got)
	}
	if got := cfg.Global.UploadTimeout.Duration; got != 0 {
		t.Fatalf("upload_timeout default must be unlimited (0), got %s", got)
	}
	if got := cfg.Global.StallTimeout.Duration; got != DefaultStallTimeout {
		t.Fatalf("stall_timeout default = %s", got)
	}
}

func TestTimeoutParsing(t *testing.T) {
	t.Parallel()

	cases := []struct {
		toml string
		want time.Duration
	}{
		{`upload_timeout = "6h"`, 6 * time.Hour},
		{`upload_timeout = "1h30m"`, 90 * time.Minute},
		{`upload_timeout = "0"`, 0},
		{`upload_timeout = 0`, 0},
		{`upload_timeout = 7200`, 2 * time.Hour},
		{`upload_timeout = "7200"`, 2 * time.Hour},
		{`upload_timeout = 1.5`, 1500 * time.Millisecond},
	}
	for _, tc := range cases {
		cfg, err := Load(writeConfig(t, tc.toml))
		if err != nil {
			t.Fatalf("%s: load: %v", tc.toml, err)
		}
		if got := cfg.Global.UploadTimeout.Duration; got != tc.want {
			t.Fatalf("%s: got %s, want %s", tc.toml, got, tc.want)
		}
	}
}

func TestTimeoutRejectsInvalidValues(t *testing.T) {
	t.Parallel()

	for _, bad := range []string{`stall_timeout = "-1m"`, `upload_timeout = "forever"`, `connect_timeout = -5`, `upload_timeout = true`} {
		if _, err := Load(writeConfig(t, bad)); err == nil {
			t.Fatalf("%s: expected error", bad)
		}
	}
}

func TestTimeoutWarnsWhenTransferCanHangForever(t *testing.T) {
	t.Parallel()

	cfg, err := Load(writeConfig(t, "upload_timeout = \"0\"\nstall_timeout = \"0\""))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !strings.Contains(strings.Join(cfg.Warnings, "\n"), "never be aborted") {
		t.Fatalf("expected a warning, got %v", cfg.Warnings)
	}
}
