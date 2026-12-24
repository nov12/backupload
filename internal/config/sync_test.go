package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const syncConfig = `
[storage.box]
type = "local"
root = "{dir}/box"

[storage.nas]
type = "webdav"
endpoint = "https://dav.example.com"
username = "u"
password = "p"
remote_path = "/default/"

[[tasks]]
name = "photos"
mode = "sync"
sources = ["{dir}/photos"]
{options}
[[tasks.targets]]
storage = "nas"
remote_path = "/photos/"
{more}
`

func loadSyncConfig(t *testing.T, options, more string) (Config, error) {
	t.Helper()
	dir := t.TempDir()
	body := strings.NewReplacer("{options}", options, "{more}", more).Replace(syncConfig)
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(body, "{dir}", dir)), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestSyncTaskResolves(t *testing.T) {
	t.Parallel()
	cfg, err := loadSyncConfig(t, "", "[[tasks]]\nname = \"docs\"\nsources = [\"{dir}/docs\"]\n[[tasks.targets]]\nstorage = \"box\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 0 || !HasSyncTasks(cfg) {
		t.Fatalf("warnings %q, HasSyncTasks %v", cfg.Warnings, HasSyncTasks(cfg))
	}
	tasks, err := PreviewTasks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	docs, photos := tasks[0], tasks[1]
	if docs.Mode != ModeArchive || docs.IsSync() || docs.SyncDir != "" {
		t.Errorf("tasks without mode stay archive tasks: %+v", docs)
	}
	if !photos.IsSync() || photos.SyncDir != filepath.Join(cfg.Global.WorkDir, "sync", "photos") {
		t.Errorf("photos: mode %q, sync dir %q", photos.Mode, photos.SyncDir)
	}

	cfg, err = loadSyncConfig(t, "enabled = false", "")
	if err != nil || HasSyncTasks(cfg) {
		t.Errorf("a disabled sync task is not run: %v", err)
	}
}

func TestSyncTaskValidation(t *testing.T) {
	t.Parallel()
	other := func(name, remotePath string) string {
		return "[[tasks]]\nname = \"" + name + "\"\nmode = \"sync\"\nsources = [\"/other/photos\"]\n[[tasks.targets]]\nstorage = \"nas\"\nremote_path = \"" + remotePath + "\"\n"
	}
	for name, c := range map[string]struct{ options, more, want string }{
		"unstable path":                {"", "[[tasks.targets]]\nstorage = \"nas\"\nsubdir = \"{hostname}/{time}/\"\n", "{time}"},
		"date in path":                 {"", "[[tasks.targets]]\nstorage = \"nas\"\nremote_path = \"/{date}/\"\n", "{date}"},
		"stable placeholders are fine": {"", "[[tasks.targets]]\nstorage = \"nas\"\nremote_path = \"/{task}/{hostname}/\"\n", ""},
		"encrypt without key":          {"encrypt = true", "", "age_recipient is empty"},
		"openssl without password":     {"encrypt = true\nencryption_method = \"openssl\"", "", "password is empty"},
		"age with a password":          {"encrypt = true\npassword = \"secret\"", "", "needs age_recipient"},
		"openssl":                      {"encrypt = true\nencryption_method = \"openssl\"\npassword = \"secret\"", "", ""},
		"same destination":             {"", other("more", "photos"), "overwrite each other"},
		"other destination":            {"", other("more", "/photos2/"), ""},
		"same target twice":            {"", "[[tasks.targets]]\nstorage = \"nas\"\nremote_path = \"/photos\"\n", "twice"},
		"onto itself":                  {"", "[storage.here]\ntype = \"local\"\nroot = \"{dir}\"\n[[tasks]]\nname = \"x\"\nmode = \"sync\"\nsources = [\"{dir}/photos\"]\n[[tasks.targets]]\nstorage = \"here\"\n", "onto itself"},
	} {
		_, err := loadSyncConfig(t, c.options, c.more)
		if c.want == "" && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: want an error containing %q, got %v", name, c.want, err)
		}
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	for body, want := range map[string]string{
		"[[tasks]]\nname = \"a\"\nmode = \"mirror\"\nsources = [\"/x\"]\n":                                                                                                        "unsupported mode",
		"[global]\nkeep_archive_mode = \"all\"\n[[tasks]]\nname = \"a\"\nmode = \"sync\"\nsources = [\"/x\"]\n":                                                                   "at least one target",
		"[storage.b]\ntype = \"local\"\nroot = \"/b\"\n[[tasks]]\nname = \"a\"\nmode = \"sync\"\nsources = [\"/x/photos\", \"/y/photos/\"]\n[[tasks.targets]]\nstorage = \"b\"\n": "both uploaded as",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error containing %q, got %v", want, err)
		}
	}
}

// Settings that do nothing are pointed out, but only when set on the task:
// [global] ones are meant for the archive tasks.
func TestSyncTaskWarnsAboutArchiveSettings(t *testing.T) {
	t.Parallel()
	cfg, err := loadSyncConfig(t, "compress = false\nfilename_template = \"x\"", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "compress, filename_template") {
		t.Fatalf("warnings: %q", cfg.Warnings)
	}
}
