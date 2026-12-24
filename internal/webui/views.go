//go:build webui

package webui

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/runner"
	"github.com/nov12/backupload/internal/status"
)

// snapshot is config + state as currently on disk.
type snapshot struct {
	Config    config.Config
	Tasks     []config.ResolvedTask
	State     runner.State
	ConfigErr string
	StateErr  string
}

func (s *Server) loadSnapshot() snapshot {
	var snap snapshot
	cfg, err := config.Load(s.opts.ConfigPath)
	if err != nil {
		snap.ConfigErr = err.Error()
		return snap
	}
	tasks, err := config.PreviewTasks(cfg)
	if err != nil {
		snap.ConfigErr = err.Error()
		return snap
	}
	snap.Config, snap.Tasks = cfg, tasks
	// The state file is replaced atomically by the runner, so reading it
	// while a run is in progress is safe.
	state, err := runner.NewStateStore(cfg.Global.StateFile).Load()
	if err != nil {
		snap.StateErr = err.Error()
		state = runner.State{Tasks: map[string]runner.TaskState{}}
	}
	snap.State = state
	return snap
}

func (snap snapshot) task(name string) (config.ResolvedTask, bool) {
	for _, task := range snap.Tasks {
		if task.Name == name {
			return task, true
		}
	}
	return config.ResolvedTask{}, false
}

// Result values shown in the UI besides runner.Result*.
const (
	resultRunning = "running"
	resultUnknown = status.ResultUnknown // succeeded before results were recorded
	resultNever   = status.ResultNever
)

// displayResult picks what the status badge of a task shows.
// running is about runs started here; a sync started elsewhere is known too,
// from the lock of the task.
func displayResult(info status.Task, running bool) string {
	if running || (info.Sync != nil && info.Sync.Running) {
		return resultRunning
	}
	return info.Result
}

type taskRow struct {
	Name        string
	Enabled     bool
	Sync        bool
	Result      string
	LastError   string
	LastAttempt time.Time
	LastSuccess time.Time
	Pending     int
	Targets     []string
}

type overviewData struct {
	snapshot
	Rows         []taskRow
	Enabled      int
	Failed       int
	PendingTotal int
	Current      *job
}

func (s *Server) overview() overviewData {
	data := overviewData{snapshot: s.loadSnapshot(), Current: s.jobs.current()}
	for _, task := range data.Tasks {
		ts := data.State.Tasks[task.Name]
		running := data.Current != nil && data.Current.covers(task.Name, task.Enabled)
		info := status.TaskOf(task, ts)
		row := taskRow{
			Name: task.Name, Enabled: task.Enabled, Sync: info.Sync != nil, Result: displayResult(info, running), LastError: info.LastError,
			LastAttempt: info.LastAttempt, LastSuccess: info.LastSuccess, Pending: info.Waiting(), Targets: info.Targets,
		}
		if task.Enabled {
			data.Enabled++
		}
		if row.Result == runner.ResultFailed || row.Result == runner.ResultInterrupted {
			data.Failed++
		}
		data.PendingTotal += row.Pending
		data.Rows = append(data.Rows, row)
	}
	return data
}

// archiveFile is one archive on disk (pending or retained).
type archiveFile struct {
	Name     string
	Path     string
	Size     int64
	ModTime  time.Time
	Missing  bool
	Uploaded []string // target names already reached (pending archives)
}

type taskDetailData struct {
	snapshot
	Task     config.ResolvedTask
	State    runner.TaskState
	Result   string
	Sync     *status.Sync // nil for archive tasks
	Waiting  int          // archives, or files of a sync task
	Pending  []archiveFile
	Retained []archiveFile
	Running  bool
	ListErr  string
}

func (s *Server) taskDetail(name string) (taskDetailData, bool) {
	data := taskDetailData{snapshot: s.loadSnapshot()}
	if data.ConfigErr != "" {
		return data, true
	}
	task, ok := data.task(name)
	if !ok {
		return data, false
	}
	data.Task = task
	data.State = data.snapshot.State.Tasks[name]
	current := s.jobs.current()
	data.Running = current != nil && current.covers(name, task.Enabled)
	info := status.TaskOf(task, data.State)
	data.Result, data.Waiting, data.Sync = displayResult(info, data.Running), info.Waiting(), info.Sync
	if data.Sync != nil {
		data.State = runner.TaskState{LastResult: info.Result, LastError: info.LastError, LastAttemptAt: info.LastAttempt, LastRunAt: info.LastSuccess}
		return data, true
	}

	targetNames := map[string]string{}
	for _, target := range task.Targets {
		targetNames[target.ID] = target.Name
	}
	pending, err := listArchives(task.PendingDir)
	if err != nil {
		data.ListErr = err.Error()
	}
	for i := range pending {
		for _, id := range data.State.UploadedTargets[pending[i].Name] {
			if targetName, ok := targetNames[id]; ok {
				pending[i].Uploaded = append(pending[i].Uploaded, targetName)
			}
		}
	}
	data.Pending = pending

	for _, path := range data.State.RetainedArchives {
		file := archiveFile{Name: filepath.Base(path), Path: path}
		if info, err := os.Stat(path); err == nil {
			file.Size, file.ModTime = info.Size(), info.ModTime()
		} else {
			file.Missing = true
		}
		data.Retained = append(data.Retained, file)
	}
	sort.Slice(data.Retained, func(i, j int) bool { return data.Retained[i].Name > data.Retained[j].Name })
	return data, true
}

// listArchives lists the archives waiting in a pending directory, newest first.
func listArchives(dir string) ([]archiveFile, error) {
	archives, err := status.ListArchives(dir)
	files := make([]archiveFile, 0, len(archives))
	for _, a := range archives {
		files = append(files, archiveFile{Name: a.Name, Path: a.Path, Size: a.Size, ModTime: a.ModTime})
	}
	return files, err
}

// logTail is the end of global.log_file.
type logTail struct {
	Path      string
	Text      string
	Size      int64
	Truncated bool
	Err       string
}

const logTailBytes = 128 << 10

func readLogTail(path string) logTail {
	tail := logTail{Path: path}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return tail
	}
	if err != nil {
		tail.Err = err.Error()
		return tail
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		tail.Err = err.Error()
		return tail
	}
	tail.Size = info.Size()
	offset := tail.Size - logTailBytes
	if offset < 0 {
		offset = 0
	}
	data, err := io.ReadAll(io.NewSectionReader(file, offset, tail.Size-offset))
	if err != nil {
		tail.Err = err.Error()
		return tail
	}
	if offset > 0 { // drop the partial first line
		tail.Truncated = true
		if index := strings.IndexByte(string(data), '\n'); index >= 0 {
			data = data[index+1:]
		}
	}
	tail.Text = strings.ToValidUTF8(string(data), "")
	return tail
}
