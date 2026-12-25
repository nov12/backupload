package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/service"
)

// daemonMaxSleep bounds one wait of the scheduler, so it notices soon when
// the clock was set or the machine slept.
const daemonMaxSleep = 30 * time.Second

// daemonHost is what `daemon` runs on; tests replace it.
type daemonHost struct {
	ctx        context.Context // ends the daemon, as SIGINT/SIGTERM do
	executable string
	now        func() time.Time
	after      func(time.Duration) <-chan time.Time
}

type daemonOptions struct {
	at         string
	syncEvery  string
	noSchedule bool
	noWebUI    bool
}

func daemonCommand() *command {
	return &command{
		name:    "daemon",
		summary: "Stay in the foreground: run on a schedule and serve the web UI (for containers)",
		config:  true,
		details: `Does what service install sets up, in one process, for machines without
systemd or cron such as containers; it is the default command of the Docker
image. Every day at the --at times it starts 'run', and for tasks with
mode = "sync" also 'run --mode sync' every --sync-every. Both read the config
file anew, so edits apply to the next run. With webui.username and
webui.password_hash set (backupload-webui), it also starts 'serve'; changes
to [webui] need a restart.

A run missed while the daemon was not running is not caught up. Times are in
the local time zone; set TZ to change it, e.g. TZ=Europe/Berlin.

SIGTERM or Ctrl-C stops the web UI and running backups, which save their
state first. On systemd and OpenWrt use service install instead.`,
		setup: func(app *App, fs *flagSet, opts *globalOptions) func([]string) error {
			var o daemonOptions
			fs.stringVar(&o.at, "", "at", "<HH:MM,...>", defaultRunTime, "Daily run times (default "+defaultRunTime+")")
			fs.stringVar(&o.syncEvery, "", "sync-every", "<duration>", "", "How often to run tasks with mode = \"sync\", e.g. 1m or 1h; 0: only with the daily run (default "+defaultSyncInterval+")")
			fs.boolVar(&o.noSchedule, "", "no-schedule", false, "Do not run or sync on a schedule (web UI only)")
			fs.boolVar(&o.noWebUI, "", "no-webui", false, "Do not start the web UI")
			return func([]string) error { return app.runDaemon(opts.config, o) }
		},
	}
}

// daemonJob is one schedule of the daemon.
type daemonJob struct {
	args []string // after -c <config>
	next func(after time.Time) time.Time
	due  time.Time
	// wanted, when set, is asked at every due time whether to run at all.
	wanted func() bool
}

func (app *App) runDaemon(configPath string, o daemonOptions) error {
	var times []string
	var syncEvery time.Duration
	var err error
	if o.noSchedule {
		if o.syncEvery != "" {
			return usageErrorf("daemon", "use either --sync-every or --no-schedule, not both")
		}
	} else {
		if times, err = service.ParseTimes(o.at); err != nil {
			return &usageError{command: "daemon", err: fmt.Errorf("--at: %w", err)}
		}
		every := o.syncEvery
		if every == "" {
			every = defaultSyncInterval
		}
		if syncEvery, err = service.ParseInterval(every); err != nil {
			return &usageError{command: "daemon", err: fmt.Errorf("--sync-every: %w", err)}
		}
	}

	absConfig, err := filepath.Abs(configPath)
	if err != nil {
		return err
	}
	loaded, err := app.loadConfig(absConfig)
	if err != nil {
		return err
	}

	host := app.daemons
	if host == nil {
		executable, err := os.Executable()
		if err != nil {
			return fmt.Errorf("locate this binary: %w", err)
		}
		host = &daemonHost{ctx: context.Background(), executable: executable, now: time.Now, after: time.After}
	}

	var lock sync.Mutex
	stdout, stderr := sharedWriter(&lock, app.stdout), sharedWriter(&lock, app.stderr)
	logf := func(level, format string, args ...any) {
		_, _ = fmt.Fprintf(stdout, "%s [%s] daemon: %s\n", host.now().Format("2006/01/02 15:04:05"), level, fmt.Sprintf(format, args...))
	}

	webUI := false
	if !o.noWebUI {
		switch problem := webUIServiceProblem(loaded); {
		case problem == nil:
			webUI = true
		case buildVariant != "":
			logf("INFO", "web UI off: %v", problem)
		}
	}
	if o.noSchedule && !webUI {
		return errors.New("nothing to do: no schedule (--no-schedule) and no web UI")
	}

	ctx, stop := signal.NotifyContext(host.ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Every command is a process of its own, as under cron: it reads the
	// config anew, takes the same locks and cannot take the daemon down.
	var running sync.WaitGroup
	start := func(args ...string) <-chan error {
		done := make(chan error, 1)
		cmd := exec.CommandContext(ctx, host.executable, append([]string{"-c", absConfig}, args...)...)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		// The daemon alone passes signals on: a second one, e.g. Ctrl-C
		// reaching the whole process group, would kill a run that is still
		// saving its state.
		ownProcessGroup(cmd)
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		if err := cmd.Start(); err != nil {
			done <- err
			return done
		}
		running.Add(1)
		go func() {
			defer running.Done()
			done <- cmd.Wait()
		}()
		return done
	}

	now := host.now()
	var jobs []*daemonJob
	if !o.noSchedule {
		jobs = append(jobs, &daemonJob{args: []string{"run"}, next: func(after time.Time) time.Time { return nextDaily(after, times) }})
		logf("INFO", "running all tasks daily at %s (%s)", strings.Join(times, ", "), now.Format("MST, UTC-07:00"))
		if syncEvery > 0 {
			jobs = append(jobs, &daemonJob{
				args: []string{"run", "--mode", "sync"},
				next: func(after time.Time) time.Time { return nextInterval(after, syncEvery) },
				// Checked every time, so a first sync task added later is
				// picked up. A broken config is left to run to report.
				wanted: func() bool {
					cfg, err := config.Load(absConfig)
					return err != nil || config.HasSyncTasks(cfg)
				},
			})
			if config.HasSyncTasks(loaded) {
				logf("INFO", "syncing every %s", service.FormatInterval(syncEvery))
			}
		}
		if zone := strings.TrimPrefix(os.Getenv("TZ"), ":"); zone != "" && !filepath.IsAbs(zone) && !service.ValidZone(zone) {
			logf("WARN", "TZ=%q is not a time zone name such as Europe/Berlin; times are probably UTC", zone)
		}
		for _, job := range jobs {
			job.due = job.next(now)
		}
		logf("INFO", "next daily run: %s", jobs[0].due.Format("2006-01-02 15:04"))
	}

	var webExit <-chan error
	if webUI {
		webExit = start("serve")
	}

	for {
		now = host.now()
		wait := daemonMaxSleep
		for _, job := range jobs {
			if !now.Before(job.due) {
				job.due = job.next(now)
				if job.wanted == nil || job.wanted() {
					done, name := start(job.args...), strings.Join(job.args, " ")
					running.Add(1)
					go func() {
						defer running.Done()
						if err := <-done; err != nil && ctx.Err() == nil {
							logf("WARN", "%s failed: %v", name, err)
						}
					}()
				}
			}
			wait = min(wait, job.due.Sub(now))
		}
		select {
		case <-ctx.Done():
			stop() // a second signal ends the daemon at once
			logf("INFO", "stopping; running backups save their state first")
			running.Wait()
			return nil
		case err := <-webExit:
			if ctx.Err() != nil {
				webExit = nil
				continue
			}
			cancel()
			running.Wait()
			if err == nil {
				return errors.New("the web UI stopped")
			}
			return fmt.Errorf("the web UI stopped: %w", err)
		case <-host.after(wait):
		}
	}
}

// nextDaily is the first of the daily times (HH:MM, from service.ParseTimes)
// after `after`, in its time zone.
func nextDaily(after time.Time, times []string) time.Time {
	var next time.Time
	year, month, day := after.Date()
	for offset := 0; offset <= 1; offset++ {
		for _, clock := range times {
			t, err := time.Parse("15:04", clock)
			if err != nil {
				continue // ParseTimes lets none through
			}
			candidate := time.Date(year, month, day+offset, t.Hour(), t.Minute(), 0, 0, after.Location())
			if candidate.After(after) && (next.IsZero() || candidate.Before(next)) {
				next = candidate
			}
		}
	}
	return next
}

// nextInterval is the first multiple of every (from service.ParseInterval),
// counted from midnight as cron does, after `after`.
func nextInterval(after time.Time, every time.Duration) time.Time {
	year, month, day := after.Date()
	midnight := time.Date(year, month, day, 0, 0, 0, 0, after.Location())
	// Counting elapsed time keeps the result after `after` on the days the
	// clock is turned, too.
	next := midnight.Add((after.Sub(midnight)/every + 1) * every)
	if tomorrow := time.Date(year, month, day+1, 0, 0, 0, 0, after.Location()); next.After(tomorrow) {
		return tomorrow
	}
	return next
}

// sharedWriter lets the daemon and its commands write to w at once. A file is
// handed to the commands as it is.
func sharedWriter(lock *sync.Mutex, w io.Writer) io.Writer {
	if file, ok := w.(*os.File); ok {
		return file
	}
	return &lockedWriter{lock: lock, w: w}
}

type lockedWriter struct {
	lock *sync.Mutex
	w    io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.lock.Lock()
	defer l.lock.Unlock()
	return l.w.Write(p)
}
