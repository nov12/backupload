// Package status reads what the last runs left behind (state file, pending
// directories, run lock) into one report per task. `backupload status` and
// the web UI both use it, so they always agree.
package status

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/runner"
)

// Result values besides runner.Result*.
const (
	// ResultUnknown: the task succeeded before results were recorded.
	ResultUnknown = "unknown"
	// ResultNever: the task has never finished a run.
	ResultNever = "never"
)

// ResultOf is the result a task's state shows.
func ResultOf(ts runner.TaskState) string {
	switch {
	case ts.LastResult != "":
		return ts.LastResult
	case !ts.LastRunAt.IsZero():
		return ResultUnknown
	default:
		return ResultNever
	}
}

// Archive is one archive file on disk.
type Archive struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modified"`
}

// ListArchives lists the archives waiting in a pending directory, newest
// first, by the runner's rule (regular files, not hidden). A missing
// directory has none.
func ListArchives(dir string) ([]Archive, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []Archive
	for _, entry := range entries {
		if !entry.Type().IsRegular() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		files = append(files, Archive{Name: entry.Name(), Path: filepath.Join(dir, entry.Name()), Size: info.Size(), ModTime: info.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].ModTime.After(files[j].ModTime) })
	return files, nil
}

// Task is the status of one task.
type Task struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Result  string `json:"result"`
	// LastError is the error of the last run when it failed.
	LastError string `json:"last_error,omitempty"`
	// LastAttempt is when the last run started; LastSuccess when the task
	// last finished with every archive uploaded.
	LastAttempt time.Time `json:"last_attempt,omitzero"`
	LastSuccess time.Time `json:"last_success,omitzero"`
	PendingDir  string    `json:"pending_dir"`
	Pending     []Archive `json:"pending"`
	PendingErr  string    `json:"pending_error,omitempty"`
	Targets     []string  `json:"targets"`
	// Problems says what needs attention (enabled tasks only); see Check.
	Problems []string `json:"problems"`
}

// Report is the status of every task.
type Report struct {
	ConfigPath string `json:"config"`
	StateFile  string `json:"state_file"`
	StateErr   string `json:"state_error,omitempty"`
	// Running reports a run holding the run lock; RunHolder names it.
	Running   bool   `json:"running"`
	RunHolder string `json:"run_holder,omitempty"`
	LockErr   string `json:"lock_error,omitempty"`
	Tasks     []Task `json:"tasks"`
	OK        bool   `json:"ok"`
}

// TaskOf combines a task's configuration with its state.
func TaskOf(task config.ResolvedTask, ts runner.TaskState) Task {
	t := Task{
		Name: task.Name, Enabled: task.Enabled, Result: ResultOf(ts), LastError: ts.LastError,
		LastAttempt: ts.LastAttemptAt, LastSuccess: ts.LastRunAt, PendingDir: task.PendingDir,
		Pending: []Archive{}, Targets: []string{}, Problems: []string{},
	}
	if t.LastAttempt.IsZero() { // state files from before results were recorded
		t.LastAttempt = ts.LastRunAt
	}
	for _, target := range task.Targets {
		t.Targets = append(t.Targets, target.Name)
	}
	pending, err := ListArchives(task.PendingDir)
	if err != nil {
		t.PendingErr = err.Error()
	}
	if pending != nil {
		t.Pending = pending
	}
	return t
}

// Collect reads the state of tasks (resolved from cfg). Problems are judged
// at now; with maxAge > 0, a last success older than that is one too.
func Collect(cfg config.Config, tasks []config.ResolvedTask, now time.Time, maxAge time.Duration) Report {
	report := Report{ConfigPath: cfg.Path, StateFile: cfg.Global.StateFile, Tasks: []Task{}}
	state, err := runner.NewStateStore(cfg.Global.StateFile).Load()
	if err != nil {
		report.StateErr = err.Error()
	}
	report.Running, report.RunHolder, err = runner.RunInProgress(cfg.Global.WorkDir)
	if err != nil {
		report.LockErr = err.Error()
	}
	report.OK = report.StateErr == ""
	for _, task := range tasks {
		t := TaskOf(task, state.Tasks[task.Name])
		if task.Enabled {
			t.Problems = Check(t, now, maxAge, report.Running)
		}
		report.OK = report.OK && len(t.Problems) == 0
		report.Tasks = append(report.Tasks, t)
	}
	return report
}

// Check lists what needs attention in an enabled task: a failed or
// interrupted last run, no successful run yet, archives waiting for upload,
// and (with maxAge > 0) a last success older than maxAge. While a run is in
// progress, archives in the pending directory are normal: every archive
// waits there until it is uploaded.
func Check(t Task, now time.Time, maxAge time.Duration, runInProgress bool) []string {
	problems := []string{}
	switch t.Result {
	case runner.ResultFailed, runner.ResultInterrupted:
		message := "last run " + t.Result
		if t.LastError != "" {
			message += ": " + firstLine(t.LastError)
		}
		problems = append(problems, message)
	case ResultNever:
		problems = append(problems, "no successful run yet")
	}
	if n := len(t.Pending); n > 0 && !runInProgress {
		problems = append(problems, fmt.Sprintf("%d archive(s) waiting for upload in %s", n, t.PendingDir))
	}
	if t.PendingErr != "" {
		problems = append(problems, "cannot read the pending directory: "+t.PendingErr)
	}
	if maxAge > 0 && !t.LastSuccess.IsZero() && now.Sub(t.LastSuccess) > maxAge {
		problems = append(problems, fmt.Sprintf("last success %s ago, more than %s", config.FormatDuration(now.Sub(t.LastSuccess).Truncate(time.Minute)), config.FormatDuration(maxAge)))
	}
	return problems
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}
