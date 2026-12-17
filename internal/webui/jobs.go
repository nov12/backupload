//go:build webui

package webui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/runner"
)

const (
	maxJobs         = 10        // finished jobs kept in memory (newest)
	maxJobOutput    = 256 << 10 // bytes of output kept per job (the tail)
	jobStatusRun    = "running"
	jobStatusOK     = "succeeded"
	jobStatusFailed = "failed"
	jobStatusCancel = "cancelled"
)

var (
	errJobRunning = errors.New("another run started from the web UI is still in progress")
	errJobsPaused = errors.New("runs are paused while the web UI upgrades itself")
)

// job is one run started from the web UI.
type job struct {
	ID          int
	Task        string // "" = all enabled tasks
	PendingOnly bool
	User        string
	Started     time.Time

	out    *logBuffer
	cancel context.CancelFunc
	done   chan struct{}

	mu        sync.Mutex
	status    string
	errText   string
	finished  time.Time
	cancelled bool
}

// describe says what the job runs, in English, for the log. Pages use the
// translated jobLabel instead.
func (j *job) describe() string {
	scope := "all tasks"
	if j.Task != "" {
		scope = "task " + j.Task
	}
	if j.PendingOnly {
		return scope + " (re-upload only)"
	}
	return scope
}

// jobLabel says what a job runs, in the page's language.
func (l *locale) jobLabel(task string, pendingOnly bool) string {
	scope := l.T("job.label.all")
	if task != "" {
		scope = l.T("job.label.task", task)
	}
	if pendingOnly {
		return l.T("job.label.pending", scope)
	}
	return scope
}

func (j *job) snapshot() (status, errText string, finished time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status, j.errText, j.finished
}

// covers reports whether the job runs the named task.
func (j *job) covers(task string, enabled bool) bool {
	return j.Task == task || (j.Task == "" && enabled)
}

// runFunc executes a job; replaced in tests.
type runFunc func(ctx context.Context, cfg config.Config, j *job, out io.Writer) error

type jobManager struct {
	mu      sync.Mutex
	nextID  int
	jobs    []*job // oldest first
	running *job
	paused  bool // set while an upgrade is installed; see pause
	wg      sync.WaitGroup
	log     io.Writer
	run     runFunc
}

func newJobManager(log io.Writer) *jobManager {
	return &jobManager{nextID: 1, log: log, run: runEngine}
}

// start launches a job unless one is already running. cfg must be freshly loaded.
func (m *jobManager) start(cfg config.Config, task string, pendingOnly bool, user string) (*job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running != nil {
		return nil, errJobRunning
	}
	if m.paused {
		return nil, errJobsPaused
	}

	ctx, cancel := context.WithCancel(context.Background())
	j := &job{
		ID: m.nextID, Task: task, PendingOnly: pendingOnly, User: user, Started: time.Now(),
		out: newLogBuffer(maxJobOutput), cancel: cancel, done: make(chan struct{}), status: jobStatusRun,
	}
	m.nextID++
	m.running = j
	m.jobs = append(m.jobs, j)
	if len(m.jobs) > maxJobs {
		m.jobs = append([]*job(nil), m.jobs[len(m.jobs)-maxJobs:]...)
	}

	// Output goes to the job buffer, the server log (journald) and global.log_file,
	// so web-started runs show up in the same log as cron runs.
	writers := []io.Writer{j.out, m.log}
	var logFile io.Closer
	if logPath := strings.TrimSpace(cfg.Global.LogFile); logPath != "" {
		if file, err := runner.OpenLogFile(logPath); err != nil {
			fmt.Fprintf(j.out, "%s [WARN] cannot open log file %s: %v\n", time.Now().Format("2006/01/02 15:04:05"), logPath, err)
		} else {
			writers = append(writers, file)
			logFile = file
		}
	}
	out := io.MultiWriter(writers...)
	fmt.Fprintf(out, "%s [INFO] web UI: user %q started run #%d: %s\n", j.Started.Format("2006/01/02 15:04:05"), user, j.ID, j.describe())

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer close(j.done)
		defer func() {
			if logFile != nil {
				_ = logFile.Close()
			}
		}()

		err := m.run(ctx, cfg, j, out)

		j.mu.Lock()
		j.finished = time.Now()
		switch {
		case j.cancelled:
			j.status = jobStatusCancel
		case err != nil:
			j.status = jobStatusFailed
		default:
			j.status = jobStatusOK
		}
		if err != nil {
			j.errText = err.Error()
		}
		j.mu.Unlock()
		cancel()

		m.mu.Lock()
		if m.running == j {
			m.running = nil
		}
		m.mu.Unlock()
	}()
	return j, nil
}

// runEngine runs the backup engine exactly like `backupload run` (keep-going).
func runEngine(ctx context.Context, cfg config.Config, j *job, out io.Writer) error {
	options := runner.RunOptions{ContinueOnError: true, PendingOnly: j.PendingOnly}
	if j.Task != "" {
		options.OnlyTasks = map[string]struct{}{j.Task: {}}
	}
	return runner.NewEngine(out, cfg.Global.LogLevel).Run(ctx, cfg, options)
}

func (m *jobManager) get(id int) *job {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

// list returns jobs newest first.
func (m *jobManager) list() []*job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*job, 0, len(m.jobs))
	for i := len(m.jobs) - 1; i >= 0; i-- {
		out = append(out, m.jobs[i])
	}
	return out
}

// pause stops new jobs from starting. It fails while a job is running, so
// an upgrade never restarts the server under a run started from the web UI.
func (m *jobManager) pause() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running != nil {
		return errJobRunning
	}
	m.paused = true
	return nil
}

func (m *jobManager) resume() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.paused = false
}

func (m *jobManager) current() *job {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

// cancel asks a running job to stop; the engine saves state and exits.
func (m *jobManager) cancel(j *job) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status != jobStatusRun {
		return false
	}
	j.cancelled = true
	j.cancel()
	return true
}

func (m *jobManager) cancelRunning() bool {
	if j := m.current(); j != nil {
		return m.cancel(j)
	}
	return false
}

// wait blocks until no job runs, or the timeout passes (returns false).
func (m *jobManager) wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// logBuffer keeps the last max bytes written and counts the total, so a
// client can poll with an offset and receive only what is new.
type logBuffer struct {
	mu    sync.Mutex
	buf   []byte
	total int64
	max   int
}

func newLogBuffer(max int) *logBuffer { return &logBuffer{max: max} }

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	b.total += int64(len(p))
	if over := len(b.buf) - b.max; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	return len(p), nil
}

// since returns output after offset. reset is true when part of it was
// already dropped; text then holds everything still kept.
func (b *logBuffer) since(offset int64) (text string, next int64, reset bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	start := b.total - int64(len(b.buf))
	if offset < start || offset > b.total {
		offset, reset = start, offset != 0
	}
	return strings.ToValidUTF8(string(b.buf[offset-start:]), ""), b.total, reset
}
