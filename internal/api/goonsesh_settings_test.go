package api

import (
	"testing"
	"time"
)

func TestAutoScanSwitchIsKept(t *testing.T) {
	dir := t.TempDir()
	b := goonseshBoard
	b.mu.Lock()
	auto, every, last, next, settings := b.autoScan, b.every, b.lastScan, b.nextScan, b.settings
	b.autoScan, b.every, b.lastScan, b.nextScan = true, 30*time.Minute, time.Now().Add(-time.Hour), time.Time{}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.autoScan, b.every, b.lastScan, b.nextScan, b.settings = auto, every, last, next, settings
		b.mu.Unlock()
	}()

	loadGoonseshSettings(dir)
	if !b.autoScanning() {
		t.Fatal("automatic scans should be on when nothing was chosen")
	}
	if err := b.setAutoScan(false); err != nil {
		t.Fatal(err)
	}
	if b.autoScanning() || !b.nextScan.IsZero() {
		t.Fatalf("off: autoScanning=%v nextScan=%v", b.autoScanning(), b.nextScan)
	}
	b.autoScan = true
	loadGoonseshSettings(dir)
	if b.autoScan {
		t.Fatal("the switch was not kept")
	}
	if err := b.setAutoScan(true); err != nil {
		t.Fatal(err)
	}
	// An hour since the last run, every 30 minutes: due now.
	if b.nextScan.After(time.Now()) {
		t.Fatalf("an overdue run should be due at once, next=%v", b.nextScan)
	}
}
