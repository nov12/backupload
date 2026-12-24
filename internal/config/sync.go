package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Task modes (tasks[].mode).
const (
	// ModeArchive packs the sources into one archive per run (default).
	ModeArchive = "archive"
	// ModeSync uploads every new or changed file on its own, under its path
	// in the source. It is one-way and never deletes anything remotely.
	ModeSync = "sync"
)

// Modes lists the valid values of tasks[].mode.
var Modes = []string{ModeArchive, ModeSync}

// IsSync reports whether the task uploads its files one by one.
func (t ResolvedTask) IsSync() bool { return t.Mode == ModeSync }

// SyncDirFor returns the directory under work_dir with the state, run lock
// and temporary files of a sync task. Every sync task has its own, so frequent
// syncs and a long archive run never wait for each other.
func SyncDirFor(workDir, taskName string) string {
	return filepath.Join(workDir, "sync", SanitizeToken(taskName))
}

// EncryptedSuffix is what encryption appends to a file name: ".age", ".enc",
// or "" without encryption.
func EncryptedSuffix(task ResolvedTask) string {
	switch {
	case !task.Encrypt:
		return ""
	case task.EncryptionMethod == "openssl":
		return ".enc"
	default:
		return ".age"
	}
}

// HasSyncTasks reports whether an enabled task has mode = "sync".
func HasSyncTasks(cfg Config) bool {
	for _, task := range cfg.Tasks {
		if task.Mode == ModeSync && boolValue(task.Enabled, true) {
			return true
		}
	}
	return false
}

// validateSyncTask checks what only applies to mode = "sync". It returns
// warnings about settings of the task that have no effect.
func validateSyncTask(task Task, resolved ResolvedTask, storages map[string]Storage) ([]string, error) {
	if len(resolved.Targets) == 0 {
		return nil, errors.New("mode = \"sync\" needs at least one target")
	}

	// Files keep their path below the source directory's own name, so two
	// sources with the same name would overwrite each other's files.
	bases := make(map[string]string, len(task.Sources))
	for _, source := range task.Sources {
		base := filepath.Base(filepath.Clean(source))
		if other, exists := bases[base]; exists {
			return nil, fmt.Errorf("sources %q and %q are both uploaded as %q; put them into separate sync tasks with different remote paths", other, source, base)
		}
		bases[base] = source
	}

	for index, target := range task.Targets {
		for _, source := range task.Sources {
			source = filepath.Clean(source)
			if local := resolved.Targets[index].LocalPath; local != "" && filepath.Join(local, filepath.Base(source)) == source {
				return nil, fmt.Errorf("target %q would write source %q onto itself", target.Storage, source)
			}
		}
		remotePath := strings.TrimSpace(target.RemotePath)
		if remotePath == "" {
			remotePath = StorageDefaultRemotePath(storages[target.Storage])
		}
		remotePath = joinRemotePath(remotePath, target.Subdir)
		for _, placeholder := range []string{"{date}", "{time}", "{rand}"} {
			if strings.Contains(remotePath, placeholder) {
				return nil, fmt.Errorf("target %q: mode = \"sync\" needs a fixed remote path, but %q contains %s and would upload every file again each time it changes", target.Storage, remotePath, placeholder)
			}
		}
	}

	// Unlike an archive task, a sync never falls back to uploading plain files.
	if resolved.Encrypt {
		switch {
		case resolved.EncryptionMethod == "openssl" && resolved.Password == "":
			return nil, errors.New("encrypt = true but password is empty")
		case resolved.EncryptionMethod == "age" && resolved.AgeRecipient == "" && resolved.Password == "":
			return nil, errors.New("encrypt = true but age_recipient is empty")
		case resolved.EncryptionMethod == "age" && resolved.AgeRecipient == "":
			// scrypt: about a second and 256 MB of memory for every single file.
			return nil, errors.New("mode = \"sync\" with encryption_method = \"age\" needs age_recipient: age is made to be slow with a password, which adds up when every file is encrypted on its own (create a key with age-keygen, or use encryption_method = \"openssl\")")
		}
	}

	var ignored []string
	for _, option := range []struct {
		key string
		set bool
	}{
		{"keep_archive_mode", task.KeepArchiveMode != nil},
		{"skip_upload_if_unchanged", task.SkipUploadIfUnchanged != nil},
		{"compress", task.Compress != nil},
		{"archive_format", task.ArchiveFormat != nil},
		{"compression_level", task.CompressionLevel != nil},
		{"output_dir", task.OutputDir != nil},
		{"filename_template", task.FileNameTemplate != nil},
		{"date_format", task.DateFormat != nil},
		{"time_format", task.TimeFormat != nil},
	} {
		if option.set {
			ignored = append(ignored, option.key)
		}
	}
	if len(ignored) > 0 {
		return []string{fmt.Sprintf("only used by archive tasks and ignored with mode = \"sync\": %s", strings.Join(ignored, ", "))}, nil
	}
	return nil, nil
}

// checkSyncOverlap rejects enabled sync tasks that would overwrite each other's
// files: the same source name below the same path of the same storage.
func checkSyncOverlap(tasks []ResolvedTask) error {
	owners := map[string]string{}
	for _, task := range tasks {
		if !task.IsSync() || !task.Enabled {
			continue
		}
		for _, target := range task.Targets {
			for _, source := range task.Sources {
				base := filepath.Base(filepath.Clean(source))
				where := strings.Trim(filepath.ToSlash(filepath.Clean("/"+target.ResolvedRemotePath)), "/")
				key := target.Name + "\x00" + where + "\x00" + base
				if other, exists := owners[key]; exists {
					if other == task.Name {
						return fmt.Errorf("task %q lists target %q with the path /%s twice", task.Name, target.Name, where)
					}
					return fmt.Errorf("sync tasks %q and %q both upload %q to /%s in storage %q and would overwrite each other's files; give them different remote paths", other, task.Name, base, where, target.Name)
				}
				owners[key] = task.Name
			}
		}
	}
	return nil
}
