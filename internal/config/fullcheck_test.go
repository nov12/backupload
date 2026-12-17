package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseDurationDays(t *testing.T) {
	t.Parallel()
	cases := map[string]time.Duration{
		"7d":     7 * 24 * time.Hour,
		"168h":   168 * time.Hour,
		"604800": 7 * 24 * time.Hour,
		"1d12h":  36 * time.Hour,
		"1.5d":   36 * time.Hour,
		"2d30m":  48*time.Hour + 30*time.Minute,
		"0":      0,
		"0d":     0,
		"90s":    90 * time.Second,
	}
	for text, want := range cases {
		got, err := ParseDuration(text)
		if err != nil || got != want {
			t.Fatalf("ParseDuration(%q) = %s, %v; want %s", text, got, err, want)
		}
	}
	for _, bad := range []string{"7x", "d", "7dd", "seven days"} {
		if _, err := ParseDuration(bad); err == nil {
			t.Fatalf("ParseDuration(%q): expected error", bad)
		}
	}
}

func TestFormatDurationRoundTrips(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{0, 7 * 24 * time.Hour, 36 * time.Hour, 10 * time.Minute, 90 * time.Second} {
		text := FormatDuration(d)
		back, err := ParseDuration(text)
		if err != nil || back != d {
			t.Fatalf("%s -> %q -> %s (%v)", d, text, back, err)
		}
	}
	if FormatDuration(7*24*time.Hour) != "7d" || FormatDuration(0) != "0" {
		t.Fatalf("unexpected formatting: %q %q", FormatDuration(7*24*time.Hour), FormatDuration(0))
	}
}

const fullCheckStorage = `
[storage.box]
type = "local"
remote_path = "./box"
`

func TestFullCheckIntervalConfig(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{`"7d"`, 7 * 24 * time.Hour},
		{`"168h"`, 168 * time.Hour},
		{`604800`, 7 * 24 * time.Hour},
		{`"0"`, 0},
	} {
		cfg, err := loadString(t, "[global]\nfull_check_interval = "+tc.value+"\n"+fullCheckStorage+`
[[tasks]]
name = "docs"
sources = ["./docs"]
keep_archive_mode = "all"
`)
		if err != nil {
			t.Fatalf("%s: %v", tc.value, err)
		}
		tasks, _ := ResolveTasks(cfg)
		if got := tasks[0].FullCheckInterval.Duration; got != tc.want {
			t.Fatalf("%s: got %s, want %s", tc.value, got, tc.want)
		}
	}
}

func TestFullCheckIntervalDefaultAndTaskOverride(t *testing.T) {
	t.Parallel()
	cfg, err := loadString(t, fullCheckStorage+`
[[tasks]]
name = "a"
sources = ["./a"]
keep_archive_mode = "all"

[[tasks]]
name = "b"
sources = ["./b"]
keep_archive_mode = "all"
full_check_interval = "1d"

[[tasks]]
name = "c"
sources = ["./c"]
keep_archive_mode = "all"
full_check_interval = 0
`)
	if err != nil {
		t.Fatal(err)
	}
	tasks, _ := ResolveTasks(cfg)
	got := map[string]time.Duration{}
	for _, task := range tasks {
		got[task.Name] = task.FullCheckInterval.Duration
	}
	if got["a"] != DefaultFullCheckInterval || got["b"] != 24*time.Hour || got["c"] != 0 {
		t.Fatalf("resolved intervals = %v", got)
	}

	data, _ := json.Marshal(tasks[0])
	if !strings.Contains(string(data), `"full_check_interval":"7d"`) {
		t.Fatalf("show -f json should include full_check_interval: %s", data)
	}
}

func TestFullCheckIntervalRejectsNegative(t *testing.T) {
	t.Parallel()
	for _, content := range []string{
		"[global]\nfull_check_interval = \"-1d\"\n" + fullCheckStorage + "\n[[tasks]]\nname = \"docs\"\nsources = [\"./docs\"]\nkeep_archive_mode = \"all\"\n",
		fullCheckStorage + "\n[[tasks]]\nname = \"docs\"\nsources = [\"./docs\"]\nkeep_archive_mode = \"all\"\nfull_check_interval = -5\n",
	} {
		if _, err := loadString(t, content); err == nil {
			t.Fatalf("expected error for:\n%s", content)
		}
	}
}
