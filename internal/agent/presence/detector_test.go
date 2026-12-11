package presence

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestServerAndDesktopPresenceDecisions(t *testing.T) {
	// Remote always notifies immediately even if desktop/tmux is active.
	activeTmux := ActivitySnapshot{HasTmux: true, TmuxAttached: true, TmuxIdleSec: 5}
	if d := EvaluateTurnCompletion("remote", false, activeTmux, 120); d != DecisionNotifyNow {
		t.Fatalf("remote turn must notify now, got %s", d)
	}

	// Watched local session always notifies immediately even if tmux is active.
	if d := EvaluateTurnCompletion("local", true, activeTmux, 120); d != DecisionNotifyNow {
		t.Fatalf("watched turn must notify now, got %s", d)
	}

	// Headless server detached tmux -> notify immediately.
	detached := ActivitySnapshot{HasTmux: true, TmuxAttached: false, TmuxIdleSec: 5}
	if d := EvaluateTurnCompletion("local", false, detached, 120); d != DecisionNotifyNow {
		t.Fatalf("detached tmux must notify now, got %s", d)
	}

	// Headless server attached tmux, user idle >= threshold -> notify immediately.
	idleTmux := ActivitySnapshot{HasTmux: true, TmuxAttached: true, TmuxIdleSec: 180}
	if d := EvaluateTurnCompletion("local", false, idleTmux, 120); d != DecisionNotifyNow {
		t.Fatalf("idle tmux must notify now, got %s", d)
	}

	// Default threshold (120s) when idleThresholdSec <= 0.
	if d := EvaluateTurnCompletion("local", false, ActivitySnapshot{HasTmux: true, TmuxAttached: true, TmuxIdleSec: 120}, 0); d != DecisionNotifyNow {
		t.Fatalf("expected default 120s threshold to notify at 120s, got %s", d)
	}

	// Headless server actively typing -> wait grace window.
	if d := EvaluateTurnCompletion("local", false, activeTmux, 120); d != DecisionWaitGrace {
		t.Fatalf("active tmux must wait grace, got %s", d)
	}

	// TTY-only active vs idle.
	activeTTY := ActivitySnapshot{HasTTY: true, TTYIdleSec: 10}
	if d := EvaluateTurnCompletion("local", false, activeTTY, 120); d != DecisionWaitGrace {
		t.Fatalf("active TTY must wait grace, got %s", d)
	}
	idleTTY := ActivitySnapshot{HasTTY: true, TTYIdleSec: 150}
	if d := EvaluateTurnCompletion("local", false, idleTTY, 120); d != DecisionNotifyNow {
		t.Fatalf("idle TTY must notify now, got %s", d)
	}

	// Desktop HID active vs locked vs idle.
	activeDesktop := ActivitySnapshot{HasDesktopHID: true, DesktopIdleSec: 15}
	if d := EvaluateTurnCompletion("local", false, activeDesktop, 120); d != DecisionWaitGrace {
		t.Fatalf("active desktop must wait grace, got %s", d)
	}
	lockedDesktop := ActivitySnapshot{HasDesktopHID: true, DesktopIdleSec: 0, ScreenLocked: true}
	if d := EvaluateTurnCompletion("local", false, lockedDesktop, 120); d != DecisionNotifyNow {
		t.Fatalf("locked desktop must notify now, got %s", d)
	}

	// No presence signal available -> safe default NotifyNow.
	if d := EvaluateTurnCompletion("local", false, ActivitySnapshot{}, 120); d != DecisionNotifyNow {
		t.Fatalf("no signals must notify now, got %s", d)
	}
}

func TestEvaluateAfterGraceEdgeCases(t *testing.T) {
	// User typed during grace window -> auto read.
	before := ActivitySnapshot{HasTmux: true, TmuxAttached: true, TmuxIdleSec: 5}
	afterTyped := ActivitySnapshot{HasTmux: true, TmuxAttached: true, TmuxIdleSec: 1}
	if d := EvaluateAfterGrace(before, afterTyped); d != DecisionAutoRead {
		t.Fatalf("expected DecisionAutoRead when keyboard activity observed, got %s", d)
	}

	// Edge case: user was already at idle==0 before and is still at idle==0 after (continuously typing).
	beforeZero := ActivitySnapshot{HasTmux: true, TmuxAttached: true, TmuxIdleSec: 0}
	afterZero := ActivitySnapshot{HasTmux: true, TmuxAttached: true, TmuxIdleSec: 0}
	if d := EvaluateAfterGrace(beforeZero, afterZero); d != DecisionAutoRead {
		t.Fatalf("expected DecisionAutoRead when idle stays 0, got %s", d)
	}

	// Edge case: user was at idle==0 before, stopped typing during grace -> idle grew to 25 -> notify.
	afterStopped := ActivitySnapshot{HasTmux: true, TmuxAttached: true, TmuxIdleSec: 25}
	if d := EvaluateAfterGrace(beforeZero, afterStopped); d != DecisionNotifyNow {
		t.Fatalf("expected DecisionNotifyNow when idle grew from 0 to 25, got %s", d)
	}

	// No activity during grace window -> notify.
	afterStill := ActivitySnapshot{HasTmux: true, TmuxAttached: true, TmuxIdleSec: 30}
	if d := EvaluateAfterGrace(before, afterStill); d != DecisionNotifyNow {
		t.Fatalf("expected DecisionNotifyNow when idle persisted, got %s", d)
	}

	// User detached tmux during grace window -> notify even if idle was low.
	afterDetached := ActivitySnapshot{HasTmux: true, TmuxAttached: false, TmuxIdleSec: 0}
	if d := EvaluateAfterGrace(before, afterDetached); d != DecisionNotifyNow {
		t.Fatalf("expected DecisionNotifyNow when tmux detached during grace, got %s", d)
	}

	// TTY idle==0 -> idle==0 -> auto read; idle grew -> notify.
	if d := EvaluateAfterGrace(ActivitySnapshot{HasTTY: true, TTYIdleSec: 0}, ActivitySnapshot{HasTTY: true, TTYIdleSec: 0}); d != DecisionAutoRead {
		t.Fatalf("expected TTY idle 0->0 auto read, got %s", d)
	}
	if d := EvaluateAfterGrace(ActivitySnapshot{HasTTY: true, TTYIdleSec: 2}, ActivitySnapshot{HasTTY: true, TTYIdleSec: 27}); d != DecisionNotifyNow {
		t.Fatalf("expected TTY idle 2->27 notify, got %s", d)
	}

	// Desktop HID active 0->0 unlocked -> auto read; locked -> notify.
	if d := EvaluateAfterGrace(ActivitySnapshot{HasDesktopHID: true, DesktopIdleSec: 0}, ActivitySnapshot{HasDesktopHID: true, DesktopIdleSec: 0}); d != DecisionAutoRead {
		t.Fatalf("expected desktop idle 0->0 auto read, got %s", d)
	}
	if d := EvaluateAfterGrace(ActivitySnapshot{HasDesktopHID: true, DesktopIdleSec: 0}, ActivitySnapshot{HasDesktopHID: true, DesktopIdleSec: 0, ScreenLocked: true}); d != DecisionNotifyNow {
		t.Fatalf("expected locked desktop to notify, got %s", d)
	}
}

func TestSampleTTYIdleSecAndParseHIDIdleTime(t *testing.T) {
	f := filepath.Join(t.TempDir(), "fake-tty")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	now := time.Now().Truncate(time.Second)
	past := now.Add(-42 * time.Second)
	if err := os.Chtimes(f, past, past); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	idle, ok := SampleTTYIdleSec(f, now)
	if !ok {
		t.Fatalf("expected SampleTTYIdleSec ok=true")
	}
	if idle < 41 || idle > 43 {
		t.Fatalf("expected idle ~42s, got %d", idle)
	}

	// Future atime clamps to 0.
	idleClamped, ok := SampleTTYIdleSec(f, past.Add(-10*time.Second))
	if !ok || idleClamped != 0 {
		t.Fatalf("expected clamped idle=0, got idle=%d ok=%v", idleClamped, ok)
	}

	// Missing path returns false.
	if _, ok := SampleTTYIdleSec(filepath.Join(t.TempDir(), "missing"), now); ok {
		t.Fatalf("expected ok=false for missing path")
	}

	// parseHIDIdleTime parses nanoseconds to whole seconds.
	sampleIoreg := `
+-o IOHIDSystem  <class IOHIDSystem, id 0x100000400>
    {
      "HIDIdleTime" = 15234567890
    }
`
	sec, ok := parseHIDIdleTime(sampleIoreg)
	if !ok || sec != 15 {
		t.Fatalf("expected 15s from ioreg output, got sec=%d ok=%v", sec, ok)
	}
	if _, ok := parseHIDIdleTime("no idle time here"); ok {
		t.Fatalf("expected ok=false when HIDIdleTime absent")
	}
}
