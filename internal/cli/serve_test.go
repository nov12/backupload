//go:build webui

package cli

import (
	"bytes"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestHashPasswordFromStdin(t *testing.T) {
	var stdout, stderr bytes.Buffer
	app := NewApp(&stdout, &stderr)
	app.stdin = strings.NewReader("correct-horse\n")
	if err := app.Run([]string{"hash-password"}); err != nil {
		t.Fatalf("hash-password: %v", err)
	}
	hash := strings.TrimSpace(stdout.String())
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("correct-horse")); err != nil {
		t.Fatalf("printed hash does not match the password: %q: %v", hash, err)
	}
	if !strings.Contains(stderr.String(), "password_hash") {
		t.Fatalf("expected config instructions on stderr, got %q", stderr.String())
	}
}

func TestHashPasswordRejectsShortPassword(t *testing.T) {
	var stdout, stderr bytes.Buffer
	app := NewApp(&stdout, &stderr)
	app.stdin = strings.NewReader("short\n")
	if err := app.Run([]string{"hash-password"}); err == nil || stdout.Len() != 0 {
		t.Fatalf("short password must be rejected without output: err=%v out=%q", err, stdout.String())
	}
}

func TestServeRefusesWithoutCredentials(t *testing.T) {
	path := writeCLIConfig(t, `
[[tasks]]
name = "docs"
sources = ["{src}"]
keep_archive_mode = "all"
`)
	_, _, err := runCLI("-c", path, "serve")
	if err == nil || !strings.Contains(err.Error(), "webui.username") || !strings.Contains(err.Error(), "hash-password") {
		t.Fatalf("expected a credentials error, got %v", err)
	}
}

func TestVersionShowsWebUIVariant(t *testing.T) {
	stdout, _, err := runCLI("version")
	if err != nil || !strings.HasSuffix(strings.TrimSpace(stdout), "(webui)") {
		t.Fatalf("version = %q, %v", stdout, err)
	}
}

func TestIsLoopbackListen(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:8080": true, "[::1]:8080": true, "localhost:80": true,
		"0.0.0.0:8080": false, ":8080": false, "192.168.1.2:8080": false,
	}
	for listen, want := range cases {
		if got := isLoopbackListen(listen); got != want {
			t.Errorf("isLoopbackListen(%q) = %v, want %v", listen, got, want)
		}
	}
}
