//go:build linux

package relayruntime

import (
	"testing"
	"time"
)

func TestLinuxProcStatAndLargeTicksNoOverflow(t *testing.T) {
	raw := []byte("42 (codex (v2) worker) S 10 42 42 0 -1 4194304 100 0 0 0 0 0 0 0 20 0 1 0 17179869184 0 0 18446744073709551615 0 0 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0")
	state, ppid, ticks, ok := parseLinuxProcStat(raw)
	if !ok {
		t.Fatal("parseLinuxProcStat returned ok=false")
	}
	if state != 'S' || ppid != 10 || ticks != 17179869184 {
		t.Fatalf("parsed (%c, %d, %d), want (S, 10, 17179869184)", state, ppid, ticks)
	}
	start, ok := linuxStartTimeFromTicks(ticks)
	if !ok {
		t.Fatal("linuxStartTimeFromTicks returned ok=false")
	}
	bootSec, ok := linuxBootTimeUnixSeconds()
	if !ok {
		t.Fatal("linuxBootTimeUnixSeconds returned ok=false")
	}
	wantSec := bootSec + ticks/linuxClockTicksPerSecond
	if start.Unix() != wantSec {
		t.Fatalf("start.Unix() = %d, want %d (overflowed?)", start.Unix(), wantSec)
	}
	if !start.After(time.Unix(bootSec, 0).Add(5 * 365 * 24 * time.Hour)) {
		t.Fatalf("expected >5yr uptime timestamp without int64 nanosecond wrap, got %s", start)
	}
}
