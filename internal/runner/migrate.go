package runner

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nov12/backupload/internal/config"
)

// absolutizeStatePaths makes the archive paths of the state absolute.
// Versions before config-relative paths recorded them as configured, so a
// relative output_dir or work_dir left paths relative to the working
// directory of that run. They are resolved against the config directory
// (where they point now) or else the current directory, whichever exists;
// a path that exists in neither is resolved against the config directory
// and dropped by the next scan as before.
func (engine *Engine) absolutizeStatePaths(configDir string, state *State) {
	cwd, _ := os.Getwd()
	changed := 0
	resolve := func(p string) string {
		if strings.TrimSpace(p) == "" || filepath.IsAbs(p) {
			return p
		}
		changed++
		var candidates []string
		for _, base := range []string{configDir, cwd} {
			if base != "" {
				candidates = append(candidates, filepath.Join(base, p))
			}
		}
		for _, candidate := range candidates {
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
		}
		if len(candidates) > 0 {
			return candidates[0]
		}
		return p
	}
	for name, ts := range state.Tasks {
		for i, p := range ts.PendingArchives {
			ts.PendingArchives[i] = resolve(p)
		}
		for i, p := range ts.RetainedArchives {
			ts.RetainedArchives[i] = resolve(p)
		}
		ts.PendingArchives = dedupeArchivePaths(ts.PendingArchives)
		ts.RetainedArchives = dedupeArchivePaths(ts.RetainedArchives)
		ts.LastArchivePath = resolve(ts.LastArchivePath)
		state.Tasks[name] = ts
	}
	if changed > 0 {
		engine.logger.Infof("migration: made %d relative archive path(s) in the state file absolute", changed)
	}
}

// migrateLegacyLayout upgrades files and state written by versions that used a
// single shared work_dir/pending directory and guessed task ownership of
// archives from file names. It runs once (state.Version < 2).
//
// Ownership of legacy files is decided by the LONGEST task name contained in
// the file name as a '_'/'.'-bounded token, so with tasks "db" and "db_full",
// "db_full_20260101.tar.gz" belongs to "db_full" (the old code gave it to both).
// Files no task claims are left untouched.
func (engine *Engine) migrateLegacyLayout(cfg config.Config, tasks []config.ResolvedTask, state *State) {
	names := make([]string, 0, len(tasks))
	byName := make(map[string]config.ResolvedTask, len(tasks))
	for _, task := range tasks {
		names = append(names, task.Name)
		byName[task.Name] = task
	}

	// 1. Move archives from the shared legacy pending dir into per-task dirs.
	legacyDir := filepath.Join(cfg.Global.WorkDir, "pending")
	if entries, err := os.ReadDir(legacyDir); err == nil {
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				continue
			}
			owner := legacyOwner(entry.Name(), names)
			oldPath := filepath.Join(legacyDir, entry.Name())
			if owner == "" {
				engine.logger.Warnf("migration: %s matches no task, left in place", oldPath)
				continue
			}
			newDir := byName[owner].PendingDir
			newPath := filepath.Join(newDir, entry.Name())
			if err := os.MkdirAll(newDir, 0o755); err != nil {
				engine.logger.Warnf("migration: cannot create %s: %v", newDir, err)
				continue
			}
			if err := os.Rename(oldPath, newPath); err != nil {
				engine.logger.Warnf("migration: cannot move %s to %s: %v", oldPath, newPath, err)
				continue
			}
			engine.logger.Infof("migration: moved pending archive %s -> %s (task %s)", oldPath, newPath, owner)
			for taskName, taskState := range state.Tasks {
				for i, p := range taskState.PendingArchives {
					if filepath.Clean(p) == filepath.Clean(oldPath) {
						taskState.PendingArchives[i] = newPath
					}
				}
				state.Tasks[taskName] = taskState
			}
		}
	}

	// 2. Seed state-tracked retention from what is already in each output_dir.
	for _, task := range tasks {
		entries, err := os.ReadDir(task.OutputDir)
		if err != nil {
			continue
		}
		taskState := state.Tasks[task.Name]
		for _, entry := range entries {
			if !entry.Type().IsRegular() || legacyOwner(entry.Name(), names) != task.Name {
				continue
			}
			taskState.RetainedArchives = appendUniquePath(taskState.RetainedArchives, filepath.Join(task.OutputDir, entry.Name()))
		}
		if len(taskState.RetainedArchives) > 0 {
			engine.logger.Infof("migration: task %s now tracks %d existing archive(s) in %s", task.Name, len(taskState.RetainedArchives), task.OutputDir)
			state.Tasks[task.Name] = taskState
		}
	}
}

// legacyOwner returns the task whose (sanitized) name is the longest bounded
// token of fileName, or "" if none matches.
func legacyOwner(fileName string, taskNames []string) string {
	sorted := append([]string(nil), taskNames...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if len(sorted[i]) != len(sorted[j]) {
			return len(sorted[i]) > len(sorted[j])
		}
		return sorted[i] < sorted[j]
	})
	for _, name := range sorted {
		if fileMatchesTask(fileName, config.SanitizeToken(name)) {
			return name
		}
	}
	return ""
}

// fileMatchesTask reports whether fileName contains token bounded by '_', '.'
// or the start/end of the name.
func fileMatchesTask(fileName, token string) bool {
	n := len(token)
	if n == 0 {
		return false
	}
	for i := 0; i <= len(fileName)-n; i++ {
		if fileName[i:i+n] != token {
			continue
		}
		leftOK := i == 0 || fileName[i-1] == '_' || fileName[i-1] == '.'
		rightOK := i+n == len(fileName) || fileName[i+n] == '_' || fileName[i+n] == '.'
		if leftOK && rightOK {
			return true
		}
	}
	return false
}

// appendUniquePath appends p unless an equal (cleaned) path is present.
func appendUniquePath(paths []string, p string) []string {
	clean := filepath.Clean(p)
	for _, existing := range paths {
		if filepath.Clean(existing) == clean {
			return paths
		}
	}
	return append(paths, p)
}
