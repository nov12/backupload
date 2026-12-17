package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func loadString(t *testing.T, content string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return Load(path)
}

const webdavTask = `
[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "nas"
`

func TestSecretsFromEnvironment(t *testing.T) {
	t.Setenv("BL_TEST_NAS_PASS", "s3cr3t-from-env")
	t.Setenv("BL_TEST_NAS_USER", "alice")

	cfg, err := loadString(t, `
[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "${BL_TEST_NAS_USER}"
password = "${BL_TEST_NAS_PASS}"
`+webdavTask)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	nas := cfg.Storage["nas"]
	if nas.Username != "alice" || nas.Password != "s3cr3t-from-env" {
		t.Fatalf("env references not expanded: user=%q", nas.Username)
	}
}

func TestSecretsLiteralDollarIsUntouched(t *testing.T) {
	cfg, err := loadString(t, `
[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "u"
password = "pa$$word-${NOT_WHOLE}x"
`+webdavTask)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := cfg.Storage["nas"].Password; got != "pa$$word-${NOT_WHOLE}x" {
		t.Fatalf("partial ${...} must stay literal, got %q", got)
	}
}

func TestSecretsFromFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nas"), []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "enc"), []byte("enc-pass\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BL_TEST_CRED_DIR", dir)

	cfg, err := loadString(t, `
[global]
encrypt = true
encryption_method = "openssl"
password_file = "${BL_TEST_CRED_DIR}/enc"

[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "u"
password_file = "`+filepath.ToSlash(filepath.Join(dir, "nas"))+`"
`+webdavTask)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := cfg.Storage["nas"].Password; got != "from-file" {
		t.Fatalf("storage password_file not read, got %q", got)
	}
	tasks, err := ResolveTasks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if tasks[0].Password != "enc-pass" || !tasks[0].PasswordSet {
		t.Fatalf("global password_file not inherited by task")
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", cfg.Warnings)
	}
}

func TestSecretsErrors(t *testing.T) {
	cases := map[string]string{
		"unset env": `
[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "u"
password = "${BL_TEST_DEFINITELY_UNSET}"
`,
		"both value and file": `
[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "u"
password = "x"
password_file = "/etc/hostname"
`,
		"missing file": `
[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "u"
password_file = "/nonexistent/secret"
`,
	}
	for name, content := range cases {
		if _, err := loadString(t, content+webdavTask); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}
}

func TestUnknownKeysProduceWarnings(t *testing.T) {
	cfg, err := loadString(t, `
[global]
stall_timout = "5m"

[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "u"
password = "p"
retyr = 5

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "nas"
subdri = "x/"
`)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	joined := strings.Join(cfg.Warnings, "\n")
	for _, key := range []string{"global.stall_timout", "storage.nas.retyr", "tasks.targets.subdri"} {
		if !strings.Contains(joined, key) {
			t.Fatalf("expected warning for %s, got:\n%s", key, joined)
		}
	}
}

func TestPerStorageNetworkOverrides(t *testing.T) {
	cfg, err := loadString(t, `
[global]
stall_timeout = "20m"
retry_delay = "30s"

[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "u"
password = "p"
upload_timeout = "6h"
retry = 5

[storage.box]
type = "local"
remote_path = "./box"
stall_timeout = "0"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "nas"

[[tasks.targets]]
storage = "box"
`)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	tasks, err := ResolveTasks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	nas, box := tasks[0].Targets[0], tasks[0].Targets[1]
	if nas.UploadTimeout.Duration != 6*time.Hour || nas.StallTimeout.Duration != 20*time.Minute ||
		nas.RetryDelay.Duration != 30*time.Second || nas.ConnectTimeout.Duration != DefaultConnectTimeout || nas.Retry != 5 {
		t.Fatalf("nas resolved wrong: %+v", nas)
	}
	if box.StallTimeout.Duration != 0 || box.UploadTimeout.Duration != 0 || box.Retry != DefaultRetry {
		t.Fatalf("box resolved wrong: %+v", box)
	}
}

func TestValidationRules(t *testing.T) {
	cases := map[string]string{
		"index in remote path": `
[storage.box]
type = "local"
remote_path = "./box"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "box"
subdir = "{index}/"
`,
		"names collide after sanitization": `
[storage.box]
type = "local"
remote_path = "./box"

[[tasks]]
name = "my docs"
sources = ["./docs"]
keep_archive_mode = "all"

[[tasks]]
name = "my_docs"
sources = ["./docs"]
keep_archive_mode = "all"
`,
		"negative storage timeout": `
[storage.box]
type = "local"
remote_path = "./box"
stall_timeout = "-1s"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "box"
`,
		"bad sse": `
[storage.s3]
type = "s3"
endpoint = "https://s3.example.com"
region = "r"
bucket = "b"
access_key = "a"
secret_key = "s"
server_side_encryption = "rot13"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "s3"
`,
	}
	for name, content := range cases {
		if _, err := loadString(t, content); err == nil {
			t.Fatalf("%s: expected validation error", name)
		}
	}
}

// FTP over TLS verifies certificates by default, so leaving tls_skip_verify
// unset is the secure configuration and must not produce a warning.
func TestFTPTLSWithoutExplicitVerifyDoesNotWarn(t *testing.T) {
	cfg, err := loadString(t, `
[storage.ftp]
type = "ftp"
host = "ftp.example.com"
username = "u"
password = "p"
tls = true

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "ftp"
`)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if strings.Contains(strings.Join(cfg.Warnings, "\n"), "tls_skip_verify") {
		t.Fatalf("unexpected tls_skip_verify warning: %v", cfg.Warnings)
	}
}

func TestTemplatesAreConsistentBetweenPreviewAndRun(t *testing.T) {
	cfg, err := loadString(t, `
[global]
filename_template = "{task}_{rand}_{index}"
compress = false

[storage.box]
type = "local"
root = "./box"
remote_path = "/{rand}/"

[[tasks]]
name = "my docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "box"
`)
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	preview, _ := PreviewTasks(cfg)
	if got := preview[0].FileNameExample; got != "my_docs_{rand}_1.raw" {
		t.Fatalf("preview example = %q (uncompressed artifacts are .raw, like the real file)", got)
	}

	run, _ := ResolveTasks(cfg)
	token := run[0].RunToken
	if len(token) != 8 || strings.Contains(run[0].Targets[0].ResolvedRemotePath, "sample") {
		t.Fatalf("{rand} must be a real token in runs, got %q / %q", token, run[0].Targets[0].ResolvedRemotePath)
	}
	if run[0].Targets[0].ResolvedRemotePath != "/"+token+"/" || run[0].FileNameExample != "my_docs_"+token+"_1.raw" {
		t.Fatalf("file name and remote path must share the run token: %q %q", run[0].FileNameExample, run[0].Targets[0].ResolvedRemotePath)
	}
	if run[0].Targets[0].ID != "box|/{rand}/" {
		t.Fatalf("target ID must use the unrendered path to stay stable across runs, got %q", run[0].Targets[0].ID)
	}
}
