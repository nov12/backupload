package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCLIConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	src := filepath.Join(dir, "src.txt")
	if err := os.WriteFile(src, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	content := strings.ReplaceAll(body, "{dir}", filepath.ToSlash(dir))
	content = strings.ReplaceAll(content, "{src}", filepath.ToSlash(src))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const cliConfig = `
[global]
work_dir = "{dir}/work"
output_dir = "{dir}/out"
keep_archive_mode = "all"
encrypt = true
encryption_method = "openssl"
password = "TOP-SECRET-ENC"
stall_timeout = "15m"

[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "u"
password = "TOP-SECRET-NAS"
upload_timeout = "6h"

[storage.box]
type = "local"
remote_path = "{dir}/box"

[[tasks]]
name = "docs"
sources = ["{src}"]
filename_template = "{task}_{rand}.{ext}"

[[tasks.targets]]
storage = "nas"
`

func runCLI(args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	err := NewApp(&stdout, &stderr).Run(args)
	return stdout.String(), stderr.String(), err
}

func TestShowNeverPrintsSecrets(t *testing.T) {
	path := writeCLIConfig(t, cliConfig)
	for _, format := range []string{"text", "json"} {
		stdout, stderr, err := runCLI("-c", path, "show", "-f", format)
		if err != nil {
			t.Fatalf("show %s: %v", format, err)
		}
		if strings.Contains(stdout+stderr, "TOP-SECRET") {
			t.Fatalf("show -f %s leaked a secret:\n%s", format, stdout)
		}
	}
	stdout, _, _ := runCLI("-c", path, "show", "-f", "json")
	if !strings.Contains(stdout, `"password_set": true`) {
		t.Fatalf("json should say a password is set:\n%s", stdout)
	}
}

func TestPlanShowsEffectiveNetworkSettings(t *testing.T) {
	path := writeCLIConfig(t, cliConfig)
	stdout, _, err := runCLI("-c", path, "plan")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"upload_timeout=6h0m0s", "stall_timeout=15m0s", "connect_timeout=1m0s", "attempts=3", "docs_{rand}.tar.gz.enc", "Pending: ", "full_check_interval=7d"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("plan output missing %q:\n%s", want, stdout)
		}
	}
}

func TestRunRejectsUnknownTaskNames(t *testing.T) {
	path := writeCLIConfig(t, cliConfig)
	_, _, err := runCLI("-c", path, "run", "-t", "docs,dosc")
	if err == nil || !strings.Contains(err.Error(), "dosc") {
		t.Fatalf("expected unknown task error, got %v", err)
	}
}

func TestRunLocalEndToEnd(t *testing.T) {
	path := writeCLIConfig(t, strings.Replace(cliConfig, `storage = "nas"`, `storage = "box"`, 1))
	stdout, stderr, err := runCLI("-c", path, "run", "--fail-fast")
	if err != nil {
		t.Fatalf("run: %v\n%s\n%s", err, stdout, stderr)
	}
	if !strings.Contains(stdout, "run finished: 1 task(s) succeeded") {
		t.Fatalf("missing summary:\n%s", stdout)
	}
	box := filepath.Join(filepath.Dir(path), "box")
	entries, _ := os.ReadDir(box)
	if len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".tar.gz.enc") {
		t.Fatalf("expected one encrypted archive in %s, got %v", box, entries)
	}
}
