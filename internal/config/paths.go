package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Relative paths in config.toml are resolved against the directory that
// contains the config file, not against the working directory of the
// process. cron, systemd, procd and `serve` all start in different
// directories, and they must agree on work_dir, the state file and the run
// lock; otherwise each of them keeps its own state and the run lock no longer
// prevents overlapping runs. Installations made by earlier versions keep the
// old behaviour until they switch: see chooseBase.

// absPath resolves p against base. Empty values stay empty.
func absPath(base, p string) string {
	if strings.TrimSpace(p) == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}

// resolveRelativePaths makes every local path of cfg absolute. It runs after
// applyDefaults, so the defaults ("./data", "./output") live next to the
// config file too. Secret *_file paths may contain ${NAME} references and are
// resolved when they are read (see readSecretFile).
func resolveRelativePaths(cfg *Config, base string) {
	abs := func(p string) string { return absPath(base, p) }

	cfg.Global.WorkDir = abs(cfg.Global.WorkDir)
	cfg.Global.StateFile = abs(cfg.Global.StateFile)
	cfg.Global.LogFile = abs(cfg.Global.LogFile)
	resolveOptionPaths(&cfg.Global.BackupOptions, base)
	for index := range cfg.Tasks {
		task := &cfg.Tasks[index]
		resolveOptionPaths(&task.BackupOptions, base)
		for i, source := range task.Sources {
			task.Sources[i] = abs(source)
		}
	}
	for name, storage := range cfg.Storage {
		if IsFilesystemType(storage.Type) {
			// The local root: `root`, or remote_path in the root-less form.
			// remote_path next to a root is a path inside the storage.
			if strings.TrimSpace(storage.Root) != "" {
				storage.Root = abs(storage.Root)
			} else {
				storage.RemotePath = abs(storage.RemotePath)
			}
		}
		cfg.Storage[name] = storage
	}
	cfg.WebUI.TLSCertFile = abs(cfg.WebUI.TLSCertFile)
	cfg.WebUI.TLSKeyFile = abs(cfg.WebUI.TLSKeyFile)
}

func resolveOptionPaths(options *BackupOptions, base string) {
	if options.OutputDir != nil {
		options.OutputDir = stringPtr(absPath(base, *options.OutputDir))
	}
	if options.AgeRecipient != nil {
		value := strings.TrimSpace(*options.AgeRecipient)
		if file, ok := strings.CutPrefix(value, "file:"); ok {
			options.AgeRecipient = stringPtr("file:" + absPath(base, strings.TrimSpace(file)))
		}
	}
}

// chooseBase picks the directory relative paths are resolved against: the
// config file's directory, or, in compatibility mode, the working directory
// as in versions before 0.2.0. Compatibility mode is used while files of an
// earlier installation (state file, log file, output directories, sources)
// are found only relative to the working directory and the state file has
// not been moved next to the config file yet. It then behaves exactly like
// those versions did, so upgrading never starts over with an empty state or
// leaves pending archives behind; the warning from legacyWarning tells how to
// switch. It runs after applyDefaults, on the paths as written.
func chooseBase(cfg *Config) (base string, legacy bool) {
	cwd, err := os.Getwd()
	if err != nil || cwd == cfg.Dir {
		return cfg.Dir, false
	}
	if isRelative(cfg.Global.StateFile) && fileExists(filepath.Join(cfg.Dir, cfg.Global.StateFile)) {
		return cfg.Dir, false // already moved
	}
	for _, p := range relativeDataPaths(cfg) {
		if !fileExists(filepath.Join(cfg.Dir, p)) && fileExists(filepath.Join(cwd, p)) {
			return cwd, true
		}
	}
	return cfg.Dir, false
}

// relativeDataPaths lists the relative paths of cfg that point at existing
// data of earlier runs or at backup sources.
func relativeDataPaths(cfg *Config) []string {
	var paths []string
	add := func(p string) {
		if isRelative(p) {
			paths = append(paths, p)
		}
	}
	add(cfg.Global.StateFile)
	add(cfg.Global.LogFile)
	add(valueOrEmpty(cfg.Global.OutputDir))
	for _, task := range cfg.Tasks {
		add(valueOrEmpty(task.OutputDir))
		for _, source := range task.Sources {
			add(source)
		}
	}
	return paths
}

func isRelative(p string) bool {
	return strings.TrimSpace(p) != "" && !filepath.IsAbs(p)
}

// legacyWarning explains compatibility mode and how to leave it, with the
// absolute values of the relative [global] paths to put into the file.
func legacyWarning(cfg *Config, cwd string) string {
	var settings []string
	for _, setting := range []struct{ key, value string }{
		{"work_dir", cfg.Global.WorkDir},
		{"log_file", cfg.Global.LogFile},
		{"output_dir", valueOrEmpty(cfg.Global.OutputDir)},
	} {
		if isRelative(setting.value) {
			settings = append(settings, fmt.Sprintf("%s = %q", setting.key, filepath.Join(cwd, setting.value)))
		}
	}
	switchHow := "set absolute paths in the config file"
	if len(settings) > 0 {
		switchHow += " (in [global]: " + strings.Join(settings, ", ") + ")"
	}
	return fmt.Sprintf("compatibility mode: relative paths in %s are resolved against the current directory %s, as before 0.2.0, "+
		"because files of earlier runs are only found there. Since 0.2.0 they are relative to the config file's directory %s; "+
		"compatibility mode will be removed in a later release, and services from `service install` start in another directory. "+
		"To switch, %s, plus relative sources and output_dir of tasks, or move those files next to the config file. "+
		"`backupload plan` shows every path in use", cfg.Path, cwd, cfg.Dir, switchHow)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil || !errors.Is(err, os.ErrNotExist)
}
