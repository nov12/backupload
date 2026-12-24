package runner

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// currentStateVersion is bumped when the on-disk layout changes.
//
//	0/1: shared work_dir/pending, retention guessed from file names
//	2:   per-task pending dirs, retention tracked in RetainedArchives
//	3:   archive paths are absolute (earlier versions could record paths
//	     relative to the working directory)
const currentStateVersion = 3

// State stores task-level execution metadata for incremental behavior.
type State struct {
	Version int                  `json:"version,omitempty"`
	Tasks   map[string]TaskState `json:"tasks"`
}

// TaskState tracks per-task progress across runs.
type TaskState struct {
	LastHashAlgorithm string `json:"last_hash_algorithm"`
	// LastPlainHash is the hash (before encryption) of the most recently built archive.
	LastPlainHash string `json:"last_plain_hash"`
	// LastManifestHash fingerprints the file list (paths, sizes, mtimes) of that archive.
	LastManifestHash string `json:"last_manifest_hash,omitempty"`
	// LastFullCheckAt is when the archive content (not just the file list) was
	// last hashed and compared. The quick check is trusted only until
	// full_check_interval has passed since then.
	LastFullCheckAt time.Time `json:"last_full_check_at,omitzero"`
	// LastBuiltArchive is the file name of that archive; LastBuiltPending is
	// true until it has been uploaded to every target.
	LastBuiltArchive string `json:"last_built_archive,omitempty"`
	LastBuiltPending bool   `json:"last_built_pending,omitempty"`
	LastArchivePath  string `json:"last_archive_path"`
	// LastRunAt is when the task last finished with every archive uploaded.
	LastRunAt time.Time `json:"last_run_at"`
	// LastAttemptAt / LastResult / LastError describe the most recent real
	// (non dry-run) run of the task, whatever its outcome.
	LastAttemptAt   time.Time `json:"last_attempt_at,omitzero"`
	LastResult      string    `json:"last_result,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
	PendingArchives []string  `json:"pending_archives,omitempty"`
	// UploadedTargets maps a pending archive's file name to the IDs of the
	// targets it already reached, so a retry only uploads to the rest.
	UploadedTargets map[string][]string `json:"uploaded_targets,omitempty"`
	// RetainedArchives lists the archives this task keeps in output_dir.
	// Retention only ever deletes files from this list.
	RetainedArchives []string `json:"retained_archives,omitempty"`
}

// Values of TaskState.LastResult.
const (
	ResultSuccess     = "success"
	ResultFailed      = "failed"
	ResultInterrupted = "interrupted"
)

// maxStoredError bounds TaskState.LastError so a huge error cannot bloat the state file.
const maxStoredError = 2000

// StateStore reads and writes the JSON state file.
type StateStore struct {
	path string
}

// NewStateStore creates a new state store with the given file path.
func NewStateStore(path string) *StateStore {
	return &StateStore{path: path}
}

// Load reads state from disk. Missing files return an empty state.
func (store *StateStore) Load() (State, error) {
	if store.path == "" {
		return State{Tasks: map[string]TaskState{}}, nil
	}

	data, err := os.ReadFile(store.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return State{Tasks: map[string]TaskState{}}, nil
		}
		return State{}, err
	}

	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return State{}, err
	}
	if state.Tasks == nil {
		state.Tasks = map[string]TaskState{}
	}
	return state, nil
}

// Save writes state to disk atomically (temp file, fsync, rename).
func (store *StateStore) Save(state State) error {
	if store.path == "" {
		return nil
	}

	if state.Tasks == nil {
		state.Tasks = map[string]TaskState{}
	}

	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(store.path, data)
}

// writeFileAtomic replaces path (mode 0600) through a synced temporary file,
// creating its directory if needed.
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
