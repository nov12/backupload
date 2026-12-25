package main

import (
	"testing"
	"time"
)

// The end-to-end check, on a system without time zone files, is in
// .github/scripts/docker-smoke.sh.
func TestUseTZ(t *testing.T) {
	saved := time.Local
	t.Cleanup(func() { time.Local = saved })
	for tz, want := range map[string]string{
		"Europe/Berlin":  "Europe/Berlin",
		":Asia/Shanghai": "Asia/Shanghai",
		"UTC":            "UTC",
		"":               "UTC", // left as Go chose it
		"CST-8":          "UTC",
		"/etc/localtime": "UTC",
	} {
		time.Local = time.UTC
		useTZ(tz)
		if got := time.Local.String(); got != want {
			t.Errorf("TZ=%q: local zone %s, want %s", tz, got, want)
		}
	}
}
