package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const relativeConfig = `
[global]
log_file = "logs/run.log"
output_dir = "out"
encrypt = true
encryption_method = "age"
age_recipient = "file: keys/recipients.txt"

[storage.box]
type = "local"
remote_path = "box"

[storage.mounted]
type = "local"
root = "mnt"
remote_path = "inside/"

[storage.dav]
type = "webdav"
endpoint = "https://dav.example.com"
username = "u"
password_file = "secrets/dav"

[webui]
tls_cert_file = "tls/cert.pem"
tls_key_file = "tls/key.pem"

[[tasks]]
name = "docs"
sources = ["docs", "/abs/notes"]

[[tasks.targets]]
storage = "box"

[[tasks.targets]]
storage = "mounted"

[[tasks.targets]]
storage = "dav"

[[tasks]]
name = "other"
sources = ["other"]
output_dir = "{work_dir}/kept"

[[tasks.targets]]
storage = "box"
`

// Not parallel: changes the working directory. Every relative path must end
// up next to the config file, wherever the process was started (cron,
// systemd and serve all start in different directories).
func TestRelativePathsAreRelativeToTheConfigFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets", "dav"), []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(relativeConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, cwd := range []string{dir, t.TempDir(), "/"} {
		t.Chdir(cwd)
		arg := path
		if cwd == dir {
			arg = "config.toml"
		}
		cfg, err := Load(arg)
		if err != nil {
			t.Fatalf("cwd %s: %v", cwd, err)
		}
		if cfg.Path != path || cfg.Dir != dir {
			t.Fatalf("cwd %s: Path=%q Dir=%q", cwd, cfg.Path, cfg.Dir)
		}
		join := func(parts ...string) string { return filepath.Join(append([]string{dir}, parts...)...) }
		checks := map[string][2]string{
			"work_dir":          {cfg.Global.WorkDir, join("data")},
			"state_file":        {cfg.Global.StateFile, join("data", "state.json")},
			"log_file":          {cfg.Global.LogFile, join("logs", "run.log")},
			"output_dir":        {*cfg.Global.OutputDir, join("out")},
			"age_recipient":     {*cfg.Global.AgeRecipient, "file:" + join("keys", "recipients.txt")},
			"root-less local":   {cfg.Storage["box"].RemotePath, join("box")},
			"local root":        {cfg.Storage["mounted"].Root, join("mnt")},
			"path inside root":  {cfg.Storage["mounted"].RemotePath, "inside/"},
			"password_file":     {cfg.Storage["dav"].Password, "s3cret"},
			"tls_cert_file":     {cfg.WebUI.TLSCertFile, join("tls", "cert.pem")},
			"tls_key_file":      {cfg.WebUI.TLSKeyFile, join("tls", "key.pem")},
			"relative source":   {cfg.Tasks[0].Sources[0], join("docs")},
			"absolute source":   {cfg.Tasks[0].Sources[1], "/abs/notes"},
			"{work_dir} output": {*cfg.Tasks[1].OutputDir, join("data", "kept")},
		}
		for name, check := range checks {
			if check[0] != check[1] {
				t.Errorf("cwd %s: %s = %q, want %q", cwd, name, check[0], check[1])
			}
		}
		tasks, err := PreviewTasks(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if tasks[0].PendingDir != join("data", "pending", "docs") || tasks[0].Targets[0].LocalPath != join("box") ||
			tasks[0].Targets[1].LocalPath != join("mnt", "inside") {
			t.Errorf("cwd %s: resolved task paths %q %q %q", cwd, tasks[0].PendingDir, tasks[0].Targets[0].LocalPath, tasks[0].Targets[1].LocalPath)
		}
	}
}

// Not parallel: changes the working directory. An installation made by an
// earlier version, which resolved relative paths against the working
// directory, keeps working unchanged after the upgrade (compatibility mode)
// until its files are moved next to the config file.
func TestCompatibilityModeForEarlierInstallations(t *testing.T) {
	configDir, oldCwd := t.TempDir(), t.TempDir()
	path := filepath.Join(configDir, "config.toml")
	if err := os.WriteFile(path, []byte("[global]\noutput_dir = \"out\"\n[[tasks]]\nname = \"docs\"\nsources = [\"docs\"]\nkeep_archive_mode = \"all\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(oldCwd)

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LegacyPaths || cfg.PathBase != configDir || len(cfg.Warnings) != 0 {
		t.Fatalf("nothing of an earlier run: config-relative, no warning: %v %q %v", cfg.LegacyPaths, cfg.PathBase, cfg.Warnings)
	}

	// Earlier versions wrote the state relative to the working directory.
	if err := os.MkdirAll(filepath.Join(oldCwd, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldCwd, "data", "state.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.LegacyPaths || cfg.PathBase != oldCwd {
		t.Fatalf("an earlier installation must keep its paths: %v %q", cfg.LegacyPaths, cfg.PathBase)
	}
	for name, got := range map[string]string{
		"state_file": cfg.Global.StateFile, "work_dir": cfg.Global.WorkDir,
		"output_dir": *cfg.Global.OutputDir, "source": cfg.Tasks[0].Sources[0],
	} {
		if !strings.HasPrefix(got, oldCwd+string(filepath.Separator)) {
			t.Errorf("%s = %q, want it below %s", name, got, oldCwd)
		}
	}
	want := []string{"compatibility mode", oldCwd, configDir, `work_dir = "` + filepath.Join(oldCwd, "data") + `"`, `output_dir = "` + filepath.Join(oldCwd, "out") + `"`}
	if len(cfg.Warnings) != 1 {
		t.Fatalf("expected one warning, got %v", cfg.Warnings)
	}
	for _, w := range want {
		if !strings.Contains(cfg.Warnings[0], w) {
			t.Errorf("the warning lacks %q:\n%s", w, cfg.Warnings[0])
		}
	}

	// Started in the config directory, nothing changes either way.
	t.Chdir(configDir)
	if cfg, err = Load(path); err != nil || cfg.LegacyPaths {
		t.Fatalf("started in the config directory: %v %v", cfg.LegacyPaths, err)
	}

	// Once the state is next to the config file, the switch is made.
	t.Chdir(oldCwd)
	if err := os.MkdirAll(filepath.Join(configDir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "data", "state.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err = Load(path); err != nil || cfg.LegacyPaths || len(cfg.Warnings) != 0 || cfg.Global.WorkDir != filepath.Join(configDir, "data") {
		t.Fatalf("state moved: legacy=%v warnings=%v work_dir=%q %v", cfg.LegacyPaths, cfg.Warnings, cfg.Global.WorkDir, err)
	}
}

// Not parallel: changes the working directory. A source (or output
// directory) found only relative to the working directory also keeps the
// earlier behaviour, so an upgrade never archives an empty source set.
func TestCompatibilityModeFromSources(t *testing.T) {
	configDir, oldCwd := t.TempDir(), t.TempDir()
	path := filepath.Join(configDir, "config.toml")
	secret := filepath.Join(oldCwd, "secrets", "enc")
	if err := os.MkdirAll(filepath.Dir(secret), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("pw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(oldCwd, "Documents"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "[global]\nwork_dir = \"/var/lib/backupload\"\nencrypt = true\nencryption_method = \"openssl\"\npassword_file = \"secrets/enc\"\n" +
		"[[tasks]]\nname = \"docs\"\nsources = [\"Documents\"]\nkeep_archive_mode = \"all\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(oldCwd)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.LegacyPaths || cfg.Tasks[0].Sources[0] != filepath.Join(oldCwd, "Documents") || cfg.Global.WorkDir != "/var/lib/backupload" {
		t.Fatalf("legacy=%v source=%q work_dir=%q", cfg.LegacyPaths, cfg.Tasks[0].Sources[0], cfg.Global.WorkDir)
	}
	if got := valueOrEmpty(cfg.Global.Password); got != "pw" {
		t.Fatalf("*_file paths follow the same base: got %q", got)
	}
	if strings.Contains(cfg.Warnings[0], "work_dir =") {
		t.Fatalf("absolute settings need no suggestion:\n%s", cfg.Warnings[0])
	}
}
