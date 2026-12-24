package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"
)

// A sync task keeps two files in its sync directory (config.SyncDirFor):
//
//	state.json   the result of the last run and a few counts: small, read by
//	             `status` and the web UI, rewritten by every run
//	index.jsonl  what is known about every file, one JSON record per line
//
// The index is only appended to: the last record of a path wins. A frequent
// sync that finds one changed file in 100,000 so writes one line instead of
// rewriting megabytes (routers and Raspberry Pis keep work_dir on flash), and
// a crash loses at most the line being written. It is rewritten when most of
// its lines are outdated. Losing the index is harmless: every file is
// uploaded again.
const (
	syncStateFile    = "state.json"
	syncIndexFile    = "index.jsonl"
	syncIndexVersion = 1
	// goneAfter is how long files missing from the source stay in the index,
	// so that a disk that was not mounted for a while is not uploaded again.
	goneAfter = 30 * 24 * time.Hour
)

// SyncState is the outcome of the last runs of a sync task.
type SyncState struct {
	// LastRunAt is when a run last left every file uploaded to every target.
	LastRunAt time.Time `json:"last_run_at,omitzero"`
	// LastAttemptAt / LastResult / LastError are as in TaskState.
	LastAttemptAt time.Time `json:"last_attempt_at,omitzero"`
	LastResult    string    `json:"last_result,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	// LastUploadAt is when a file was last uploaded.
	LastUploadAt time.Time `json:"last_upload_at,omitzero"`
	// Files and Bytes describe the source as of the last complete scan.
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
	// PendingFiles counts files whose current content is not on every target.
	PendingFiles int `json:"pending_files"`
}

// TaskState returns the part of the state that archive tasks have too.
func (s SyncState) TaskState() TaskState {
	return TaskState{LastRunAt: s.LastRunAt, LastAttemptAt: s.LastAttemptAt, LastResult: s.LastResult, LastError: s.LastError}
}

// LoadSyncState reads the state of the sync task with this sync directory. A
// task that never ran has an empty one.
func LoadSyncState(syncDir string) (SyncState, error) {
	var state SyncState
	data, err := os.ReadFile(filepath.Join(syncDir, syncStateFile))
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return SyncState{}, fmt.Errorf("%s: %w", filepath.Join(syncDir, syncStateFile), err)
	}
	return state, nil
}

func saveSyncState(syncDir string, state SyncState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(syncDir, syncStateFile), data)
}

// syncRecord is what the index knows about one file. The keys are short
// because there is one record per file.
type syncRecord struct {
	// Size, ModTime (Unix nanoseconds) and Hash describe the content last
	// read; Checked (Unix seconds) is when that was. Hash is "" for a file
	// that has never been read.
	Size    int64  `json:"s"`
	ModTime int64  `json:"m"`
	Hash    string `json:"h,omitempty"`
	Checked int64  `json:"c,omitempty"`
	// Done lists the destinations (syncDest.id) that have this content.
	Done []string `json:"d,omitempty"`
	// Pending marks a file whose content did not reach every target.
	Pending bool `json:"p,omitempty"`
	// Failed marks a pending file that a target refused when last tried, as
	// opposed to one that was not tried because the target was given up.
	Failed bool `json:"x,omitempty"`
	// Gone is when the file was first missing from the source.
	Gone int64 `json:"g,omitempty"`
}

func (r *syncRecord) equal(other *syncRecord) bool {
	return r.Size == other.Size && r.ModTime == other.ModTime && r.Hash == other.Hash && r.Checked == other.Checked &&
		r.Pending == other.Pending && r.Failed == other.Failed && r.Gone == other.Gone && slices.Equal(r.Done, other.Done)
}

// syncLine is one line of the index: the header with Version, or a record.
type syncLine struct {
	Version int    `json:"version,omitempty"`
	Path    string `json:"f,omitempty"`
	// Raw is the path when it is not valid UTF-8, which JSON strings cannot
	// hold (file names in GBK, for example).
	Raw []byte `json:"r,omitempty"`
	*syncRecord
}

// syncIndex is the loaded index of one sync task.
type syncIndex struct {
	path  string
	files map[string]*syncRecord
	lines int // records in the file, outdated ones included
	// rewrite asks for a complete rewrite instead of appending: the file is
	// damaged, or records were dropped.
	rewrite bool
	file    *os.File
	err     error // the first write error
}

// openSyncIndex loads the index in syncDir. Damaged lines, such as one cut
// off by a power failure, are dropped: those files are uploaded again.
func openSyncIndex(syncDir string) (*syncIndex, error) {
	index := &syncIndex{path: filepath.Join(syncDir, syncIndexFile), files: map[string]*syncRecord{}}
	file, err := os.Open(index.path)
	if errors.Is(err, os.ErrNotExist) {
		return index, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 256<<10)
	for first := true; ; first = false {
		text, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			index.rewrite = index.rewrite || len(text) > 0 // cut off
			return index, nil
		}
		if err != nil {
			return nil, err
		}
		line := syncLine{syncRecord: &syncRecord{}}
		if err := json.Unmarshal(text, &line); err != nil {
			index.rewrite = true
			continue
		}
		if line.Version > syncIndexVersion {
			return nil, fmt.Errorf("%s was written by a newer version of backupload", index.path)
		}
		if first && line.Version > 0 {
			continue
		}
		path := line.Path
		if len(line.Raw) > 0 {
			path = string(line.Raw)
		}
		if path == "" {
			index.rewrite = true
			continue
		}
		index.files[path] = line.syncRecord
		index.lines++
	}
}

func encodeSyncLine(path string, record *syncRecord) ([]byte, error) {
	line := syncLine{Path: path, syncRecord: record}
	if !utf8.ValidString(path) {
		line.Path, line.Raw = "", []byte(path)
	}
	data, err := json.Marshal(line)
	return append(data, '\n'), err
}

// put stores the record of path, in memory and in the file.
func (x *syncIndex) put(path string, record *syncRecord) {
	x.files[path] = record
	if x.err != nil {
		return
	}
	if x.file == nil {
		if x.err = x.openForAppend(); x.err != nil {
			return
		}
	}
	data, err := encodeSyncLine(path, record)
	if err == nil {
		_, err = x.file.Write(data) // one write per line: complete even if the process is killed
	}
	x.err = err
	x.lines++
}

// drop forgets path.
func (x *syncIndex) drop(path string) {
	delete(x.files, path)
	x.rewrite = true
}

func (x *syncIndex) openForAppend() error {
	info, err := os.Stat(x.path)
	if x.rewrite || errors.Is(err, os.ErrNotExist) || (err == nil && info.Size() == 0) {
		if err := x.compact(); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	x.file, err = os.OpenFile(x.path, os.O_APPEND|os.O_WRONLY, 0o600)
	return err
}

// compact rewrites the file with the current records only.
func (x *syncIndex) compact() error {
	var out bytes.Buffer
	header, err := json.Marshal(syncLine{Version: syncIndexVersion})
	if err != nil {
		return err
	}
	out.Write(append(header, '\n'))
	for path, record := range x.files {
		data, err := encodeSyncLine(path, record)
		if err != nil {
			return err
		}
		out.Write(data)
	}
	if err := writeFileAtomic(x.path, out.Bytes()); err != nil {
		return err
	}
	x.rewrite, x.lines = false, len(x.files)
	return nil
}

// close makes what was written durable and returns the first error.
func (x *syncIndex) close() error {
	if x.file != nil {
		x.err = errors.Join(x.err, x.file.Sync(), x.file.Close())
		x.file = nil
	}
	if x.err == nil && (x.rewrite || x.lines > 2*len(x.files)+1000) {
		x.err = x.compact()
	}
	return x.err
}
