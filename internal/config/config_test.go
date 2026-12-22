package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadAndResolveTasks(t *testing.T) {
	t.Parallel()

	configFile := filepath.Join(t.TempDir(), "config.toml")
	content := `
[global]
compress = true
archive_format = "tar.gz"
compression_level = "best"
output_dir = "./archives"
encrypt = false
filename_template = "{task}_{date}_{time}.{ext}"

[storage.local_s3]
type = "s3"
remote_path = "backup/default/"
endpoint = "https://s3.example.com"
region = "ap-southeast-1"
bucket = "team-backup"
access_key = "ak"
secret_key = "sk"

[[tasks]]
name = "docs"
enabled = true
sources = ["./docs"]
exclude = ["*.tmp"]
compress = false

[[tasks.targets]]
storage = "local_s3"
remote_path = "backup/docs/"
subdir = "host1/"
`

	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(configFile)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}

	resolved, err := ResolveTasks(cfg)
	if err != nil {
		t.Fatalf("ResolveTasks returned error: %v", err)
	}

	if len(resolved) != 1 {
		t.Fatalf("expected 1 task, got %d", len(resolved))
	}

	task := resolved[0]
	if task.Name != "docs" {
		t.Fatalf("unexpected task name %q", task.Name)
	}
	if task.Compress {
		t.Fatalf("expected task-level compress override to disable compression")
	}
	if task.Encrypt {
		t.Fatalf("expected global encrypt=false to be inherited")
	}
	if want := filepath.Join(filepath.Dir(configFile), "archives"); task.OutputDir != want {
		t.Fatalf("unexpected output_dir %q", task.OutputDir)
	}
	if len(task.Targets) != 1 {
		t.Fatalf("expected 1 target, got %d", len(task.Targets))
	}
	if task.Targets[0].ResolvedRemotePath != "backup/docs/host1/" {
		t.Fatalf("unexpected remote path %q", task.Targets[0].ResolvedRemotePath)
	}
	if task.FileNameExample == "" {
		t.Fatalf("expected a rendered file name example")
	}
}

func TestLoadWarnsOnMissingAgeRecipient(t *testing.T) {
	t.Parallel()

	configFile := filepath.Join(t.TempDir(), "config.toml")
	content := `
[global]
encrypt = true
encryption_method = "age"

[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "user"
password = "pass"

[[tasks]]
name = "private"
sources = ["./private"]

[[tasks.targets]]
storage = "nas"
`

	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(configFile)
	if err != nil {
		t.Fatalf("expected no validation error but got: %v", err)
	}
	if len(cfg.Warnings) == 0 {
		t.Fatal("expected a warning for missing age_recipient but got none")
	}
}

// TestLoadRejectsNoTargetsWithNoLocalSave verifies that a task with keep_archive_mode=none
// and no upload targets is rejected during validation.
func TestLoadRejectsNoTargetsWithNoLocalSave(t *testing.T) {
	t.Parallel()

	configFile := filepath.Join(t.TempDir(), "config.toml")
	content := `
[global]
keep_archive_mode = "none"

[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "user"
password = "pass"

[[tasks]]
name = "nowhere"
sources = ["./data"]
keep_archive_mode = "none"
`

	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := Load(configFile); err == nil {
		t.Fatal("expected validation error for task with no targets and keep_archive_mode=none")
	}
}

func TestLoadAppliesDocumentedDefaults(t *testing.T) {
	t.Parallel()

	configFile := filepath.Join(t.TempDir(), "config.toml")
	content := `
[storage.local_store]
type = "local"
remote_path = "./backup"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "local_store"
`

	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(configFile)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if cfg.Global.LogLevel != "info" {
		t.Fatalf("unexpected log_level default: %q", cfg.Global.LogLevel)
	}
	dir := filepath.Dir(configFile)
	if cfg.Global.WorkDir != filepath.Join(dir, "data") {
		t.Fatalf("unexpected work_dir default: %q", cfg.Global.WorkDir)
	}
	if cfg.Global.StateFile != filepath.Join(dir, "data", "state.json") {
		t.Fatalf("unexpected state_file default: %q", cfg.Global.StateFile)
	}
	if !boolValue(cfg.Global.Compress, false) {
		t.Fatal("expected compress default to true")
	}
	if boolValue(cfg.Global.SkipUploadIfUnchanged, true) {
		t.Fatal("expected skip_upload_if_unchanged default to false")
	}
	if mode := stringValue(cfg.Global.KeepArchiveMode, nil); mode != "none" {
		t.Fatalf("unexpected keep_archive_mode default: %q", mode)
	}
	if boolValue(cfg.Global.Encrypt, true) {
		t.Fatal("expected encrypt default to false")
	}

	resolved, err := ResolveTasks(cfg)
	if err != nil {
		t.Fatalf("resolve tasks: %v", err)
	}
	if len(resolved) != 1 {
		t.Fatalf("expected 1 resolved task, got %d", len(resolved))
	}
	if resolved[0].SkipUploadIfUnchanged {
		t.Fatal("expected resolved task skip_upload_if_unchanged default to false")
	}
}

func TestLoadSupportsLocalNfsSmbStorageTypes(t *testing.T) {
	t.Parallel()

	configFile := filepath.Join(t.TempDir(), "config.toml")
	content := `
[storage.local_store]
type = "local"
remote_path = "./local-backup"

[storage.nfs_store]
type = "nfs"
remote_path = "./nfs-mount"
host = "127.0.0.1"

[storage.smb_store]
type = "smb"
remote_path = "./smb-mount"
host = "127.0.0.1"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "local_store"

[[tasks.targets]]
storage = "nfs_store"

[[tasks.targets]]
storage = "smb_store"
`

	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := Load(configFile); err != nil {
		t.Fatalf("expected config to support local/nfs/smb but got: %v", err)
	}
}

func TestLoadSupportsKeepArchiveModeLatestCount(t *testing.T) {
	t.Parallel()

	configFile := filepath.Join(t.TempDir(), "config.toml")
	content := `
[global]
keep_archive_mode = "latest:3"

[storage.local_store]
type = "local"
remote_path = "./local-backup"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "local_store"
`

	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := Load(configFile); err != nil {
		t.Fatalf("expected latest:N keep mode to be valid but got: %v", err)
	}
}

// Not parallel: it replaces the process-wide time.Local, which parallel tests read.
func TestResolveTasksUsesLocalTimeForTemplateRendering(t *testing.T) {
	originalLocal := time.Local
	time.Local = time.FixedZone("CST", 8*3600)
	t.Cleanup(func() {
		time.Local = originalLocal
	})

	cfg := Config{
		Global: GlobalConfig{
			BackupOptions: BackupOptions{
				DateFormat:       stringPtr("{y}{m}{d}"),
				TimeFormat:       stringPtr("{h}"),
				FileNameTemplate: stringPtr("{task}_{time}.{ext}"),
				Compress:         boolPtr(true),
				ArchiveFormat:    stringPtr("tar.gz"),
				CompressionLevel: stringPtr("default"),
				OutputDir:        stringPtr("./out"),
				KeepArchiveMode:  stringPtr("latest"),
				Encrypt:          boolPtr(false),
			},
		},
		Storage: map[string]Storage{
			"nas": {
				Type:       "webdav",
				Endpoint:   "https://dav.example.com",
				Username:   "user",
				Password:   "pass",
				RemotePath: "/backup/",
				Retry:      1,
			},
		},
		Tasks: []Task{
			{
				Name:    "docs",
				Enabled: boolPtr(true),
				Sources: []string{"./docs"},
				Targets: []TaskTarget{{Storage: "nas", Subdir: "{time}/"}},
			},
		},
	}

	resolved, err := ResolveTasks(cfg)
	if err != nil {
		t.Fatalf("resolve tasks: %v", err)
	}
	if len(resolved) != 1 {
		t.Fatalf("expected 1 task, got %d", len(resolved))
	}

	expectedHour := time.Now().In(time.Local).Format("15")
	if resolved[0].Targets[0].ResolvedRemotePath != "/backup/"+expectedHour+"/" {
		t.Fatalf("expected local-time rendered path /backup/%s/, got %q", expectedHour, resolved[0].Targets[0].ResolvedRemotePath)
	}
}
