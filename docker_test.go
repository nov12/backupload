package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/container"
)

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The Docker example must keep working as written, and with its commented
// parts (the sync task and the web UI) enabled.
func TestDockerExample(t *testing.T) {
	t.Setenv("NAS_PASSWORD", "secret")
	t.Setenv(container.EnvVar, "1")
	example := readText(t, "examples/docker/config.toml")
	compose := readText(t, "examples/docker/compose.yaml")

	// Commented TOML lines, not the prose between them.
	commented := regexp.MustCompile(`(?m)^# (\[|(?:name|mode|sources|storage|remote_path|username|password_hash) = )`)
	enabled := commented.ReplaceAllString(example, "$1")
	enabled = strings.Replace(enabled, `"$2a$10$..."`, `"$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"`, 1)

	for name, text := range map[string]string{"as written": example, "all enabled": enabled} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(cfg.Warnings) > 0 {
			t.Errorf("%s: warnings: %q", name, cfg.Warnings)
		}
		for _, task := range cfg.Tasks {
			for _, source := range task.Sources {
				if !strings.Contains(compose, ":"+source+":ro") {
					t.Errorf("%s: compose.yaml does not mount %s of task %s", name, source, task.Name)
				}
			}
		}
		if name == "all enabled" {
			if len(cfg.Tasks) != 2 || !config.HasSyncTasks(cfg) {
				t.Errorf("the sync task is not enabled: %d task(s)", len(cfg.Tasks))
			}
			if err := cfg.WebUI.ServeError(); err != nil {
				t.Errorf("web UI: %v", err)
			}
			if cfg.WebUI.Listen != config.ContainerWebUIListen {
				t.Errorf("web UI listens on %s", cfg.WebUI.Listen)
			}
		}
	}

	if dockerfile := readText(t, "Dockerfile"); !strings.Contains(dockerfile, "\nENV "+container.EnvVar+"=1\n") {
		t.Errorf("the Dockerfile does not set %s", container.EnvVar)
	}
}
