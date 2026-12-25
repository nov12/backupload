//go:build unix

package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNextDaily(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	at := func(text string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", text, berlin)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		after, want string
		times       []string
	}{
		{"2026-12-01 01:00", "2026-12-01 03:30", []string{"03:30"}},
		{"2026-12-01 03:30", "2026-12-02 03:30", []string{"03:30"}}, // never twice
		{"2026-12-01 04:00", "2026-12-01 15:30", []string{"03:30", "15:30"}},
		{"2026-12-31 16:00", "2027-01-01 03:30", []string{"03:30", "15:30"}},
		{"2026-10-24 12:00", "2026-10-25 03:30", []string{"03:30"}}, // clock turned back
	} {
		if got := nextDaily(at(tc.after), tc.times); !got.Equal(at(tc.want)) {
			t.Errorf("nextDaily(%s, %v) = %s, want %s", tc.after, tc.times, got, tc.want)
		}
	}
	// 02:30 does not exist on 2026-03-29, and comes twice on 2026-10-25: one
	// run on each day either way.
	for _, start := range []string{"2026-03-28 12:00", "2026-10-24 12:00"} {
		first := nextDaily(at(start), []string{"02:30"})
		second := nextDaily(first, []string{"02:30"})
		if gap := second.Sub(first); gap < 22*time.Hour || gap > 26*time.Hour {
			t.Errorf("after %s: runs at %s and %s", start, first, second)
		}
	}
}

func TestNextInterval(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	day := func(d, hour, minute int) time.Time { return time.Date(2026, 12, d, hour, minute, 0, 0, berlin) }
	for _, tc := range []struct {
		after, want time.Time
		every       time.Duration
	}{
		{day(1, 10, 2), day(1, 10, 5), 5 * time.Minute},
		{day(1, 10, 5), day(1, 10, 10), 5 * time.Minute},
		{day(1, 23, 58), day(2, 0, 0), 5 * time.Minute},
		{day(1, 7, 0), day(1, 12, 0), 6 * time.Hour},
		{day(1, 0, 0), day(2, 0, 0), 24 * time.Hour},
	} {
		if got := nextInterval(tc.after, tc.every); !got.Equal(tc.want) {
			t.Errorf("nextInterval(%s, %s) = %s, want %s", tc.after, tc.every, got, tc.want)
		}
	}
	// Across both clock changes every step moves forward, by at most the interval.
	for _, start := range []time.Time{time.Date(2026, 3, 28, 22, 0, 0, 0, berlin), time.Date(2026, 10, 24, 22, 0, 0, 0, berlin)} {
		for _, every := range []time.Duration{15 * time.Minute, 6 * time.Hour, 24 * time.Hour} {
			now := start
			for range 40 {
				next := nextInterval(now, every)
				if !next.After(now) || next.Sub(now) > every+time.Hour {
					t.Fatalf("nextInterval(%s, %s) = %s", now, every, next)
				}
				now = next
			}
		}
	}
}

// fakeBackupload writes down how it was called. `serve` and runs stay until
// they are told to stop, unless FAKE_SERVE_EXIT is set.
const fakeBackupload = `#!/bin/sh
log="$FAKE_LOG"
shift 2 # -c <config>
trap 'echo "stopped $*" >> "$log"; exit 0' TERM
echo "started $*" >> "$log"
case "$1" in
serve) [ -n "$FAKE_SERVE_EXIT" ] && exit 1 ;;
run) [ -n "$FAKE_STAY" ] || exit 0 ;;
esac
while :; do sleep 0.05; done
`

type daemonSleep struct {
	d    time.Duration
	wake chan time.Time
}

type daemonRun struct {
	t      *testing.T
	log    string
	now    time.Time
	sleeps chan daemonSleep
	cancel context.CancelFunc
	result chan error
	out    bytes.Buffer
}

func startDaemon(t *testing.T, config string, args ...string) *daemonRun {
	t.Helper()
	dir := t.TempDir()
	executable := filepath.Join(dir, "backupload")
	if err := os.WriteFile(executable, []byte(fakeBackupload), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &daemonRun{
		t: t, log: filepath.Join(dir, "calls"), now: time.Date(2026, 12, 1, 3, 20, 0, 0, time.UTC),
		sleeps: make(chan daemonSleep), cancel: cancel, result: make(chan error, 1),
	}
	t.Setenv("FAKE_LOG", r.log)
	app := NewApp(&r.out, &r.out)
	app.daemons = &daemonHost{
		ctx: ctx, executable: executable,
		now: func() time.Time { return r.now },
		after: func(d time.Duration) <-chan time.Time {
			wake := make(chan time.Time, 1)
			select {
			case r.sleeps <- daemonSleep{d, wake}:
			case <-ctx.Done():
			}
			return wake
		},
	}
	path := writeCLIConfig(t, config)
	go func() { r.result <- app.Run(append([]string{"-c", path, "daemon"}, args...)) }()
	t.Cleanup(cancel)
	return r
}

// advance moves the clock to `to`, waking the daemon as often as it asks.
func (r *daemonRun) advance(to time.Time) {
	r.t.Helper()
	for {
		select {
		case s := <-r.sleeps:
			if s.d <= 0 || s.d > daemonMaxSleep {
				r.t.Fatalf("daemon sleeps %s", s.d)
			}
			if !r.now.Before(to) {
				s.wake <- r.now // let it look once more, then wait at the next sleep
				return
			}
			r.now = r.now.Add(s.d)
			s.wake <- r.now
		case err := <-r.result:
			r.t.Fatalf("daemon ended: %v\n%s", err, r.out.String())
		case <-time.After(10 * time.Second):
			r.t.Fatal("daemon does not sleep")
		}
	}
}

func (r *daemonRun) calls() []string {
	data, err := os.ReadFile(r.log)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (r *daemonRun) count(call string) int {
	n := 0
	for _, c := range r.calls() {
		if c == call {
			n++
		}
	}
	return n
}

func (r *daemonRun) waitFor(call string, n int) {
	r.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); r.count(call) < n; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("waiting for %d × %q, got %q", n, call, r.calls())
		}
	}
}

func (r *daemonRun) stop() error {
	r.t.Helper()
	r.cancel()
	for {
		select {
		case <-r.sleeps:
		case err := <-r.result:
			return err
		case <-time.After(10 * time.Second):
			r.t.Fatal("daemon does not stop")
		}
	}
}

const daemonConfig = `
[storage.disk]
type = "local"
root = "target"

[[tasks]]
name = "docs"
sources = ["source"]
[[tasks.targets]]
storage = "disk"
`

const daemonSyncTask = `
[[tasks]]
name = "photos"
mode = "sync"
sources = ["photos"]
[[tasks.targets]]
storage = "disk"
`

const daemonWebUI = `
[webui]
username = "admin"
password_hash = "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"
`

func TestDaemonRunsOnSchedule(t *testing.T) {
	r := startDaemon(t, daemonConfig+daemonSyncTask)
	r.advance(time.Date(2026, 12, 1, 3, 41, 0, 0, time.UTC))
	r.waitFor("started run", 1)             // 03:30
	r.waitFor("started run --mode sync", 4) // 03:25, 03:30, 03:35, 03:40
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if got := r.count("started run"); got != 1 {
		t.Errorf("%d daily runs: %q", got, r.calls())
	}
	if got := r.count("started run --mode sync"); got != 4 {
		t.Errorf("%d syncs: %q", got, r.calls())
	}
	if out := r.out.String(); !strings.Contains(out, "daily at 03:30") || !strings.Contains(out, "syncing every 5m") {
		t.Errorf("output:\n%s", out)
	}
}

func TestDaemonWithoutSyncTasksOnlyRunsDaily(t *testing.T) {
	r := startDaemon(t, daemonConfig, "--at", "03:25,03:35")
	r.advance(time.Date(2026, 12, 1, 3, 40, 0, 0, time.UTC))
	r.waitFor("started run", 2)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if calls := r.calls(); len(calls) != 2 {
		t.Errorf("calls: %q", calls)
	}
}

func TestDaemonStopsWhatItStarted(t *testing.T) {
	t.Setenv("FAKE_STAY", "1")
	r := startDaemon(t, daemonConfig+daemonWebUI)
	r.advance(time.Date(2026, 12, 1, 3, 31, 0, 0, time.UTC))
	r.waitFor("started run", 1)
	if buildVariant != "" {
		r.waitFor("started serve", 1)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	// Both said goodbye before the daemon returned.
	if r.count("stopped run") != 1 {
		t.Errorf("the run was not stopped: %q", r.calls())
	}
	if buildVariant != "" && r.count("stopped serve") != 1 {
		t.Errorf("the web UI was not stopped: %q", r.calls())
	}
	if buildVariant == "" && r.count("started serve") != 0 {
		t.Errorf("a build without web UI started it: %q", r.calls())
	}
}

func TestDaemonEndsWithTheWebUI(t *testing.T) {
	if buildVariant == "" {
		t.Skip("no web UI in this build")
	}
	t.Setenv("FAKE_SERVE_EXIT", "1")
	r := startDaemon(t, daemonConfig+daemonWebUI, "--no-schedule")
	select {
	case err := <-r.result:
		if err == nil || !strings.Contains(err.Error(), "the web UI stopped") {
			t.Fatalf("err = %v", err)
		}
	case <-r.sleeps:
		s := <-r.result
		if s == nil || !strings.Contains(s.Error(), "the web UI stopped") {
			t.Fatalf("err = %v", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("daemon keeps running without its web UI")
	}
}

func TestDaemonRejectsBadSchedules(t *testing.T) {
	path := writeCLIConfig(t, daemonConfig)
	for _, args := range [][]string{
		{"--at", "25:00"}, {"--at", ""}, {"--sync-every", "7m"}, {"--no-schedule", "--sync-every", "5m"},
	} {
		if _, stderr, code := runMain(append([]string{"-c", path, "daemon"}, args...)...); code != exitUsage {
			t.Errorf("daemon %q: exit %d, %s", args, code, stderr)
		}
	}
	if _, stderr, code := runMain("-c", path, "daemon", "--no-schedule"); code != exitFailure || !strings.Contains(stderr, "nothing to do") {
		t.Errorf("nothing to do: exit %d, %s", code, stderr)
	}
}
