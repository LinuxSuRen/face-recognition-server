package guard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// fakeWaker records wake requests instead of touching the display.
type fakeWaker struct {
	mu      sync.Mutex
	wakes   int
	err     error
	reveals []bool
}

func (w *fakeWaker) Describe() string { return "test-waker" }

func (w *fakeWaker) Wake(_ context.Context, revealUnlock bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reveals = append(w.reveals, revealUnlock)
	if w.err != nil {
		return w.err
	}
	w.wakes++
	return nil
}

func (w *fakeWaker) lastReveal() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.reveals) == 0 {
		return false
	}
	return w.reveals[len(w.reveals)-1]
}

var errWakeTest = errors.New("wake command failed")

func (w *fakeWaker) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.wakes
}

func newWakeManager(t *testing.T, settings Settings, verdict Verdict,
	locker *fakeLocker, waker *fakeWaker, sink *eventSink) *Manager {
	t.Helper()
	settings.Enabled = true
	if settings.Source == "" {
		settings.Source = "image:/test/only.jpg"
	}
	if settings.LockAfterSeconds == 0 {
		settings.LockAfterSeconds = 1
	}
	if settings.CooldownSeconds == 0 {
		settings.CooldownSeconds = 60
	}
	if settings.WakeDelaySeconds == 0 {
		settings.WakeDelaySeconds = 1
	}
	if settings.WakeCooldownSeconds == 0 {
		settings.WakeCooldownSeconds = 5
	}
	manager := New(Options{
		Settings:      settings,
		Analyzer:      staticAnalyzer(verdict),
		Locker:        locker,
		Waker:         waker,
		RecordEvent:   sink.record,
		NewSource:     tickerSourceFactory(testFrame(t), 20*time.Millisecond),
		AnalysisEvery: 20 * time.Millisecond,
	})
	if err := manager.Start(); err != nil {
		t.Fatalf("starting guard: %v", err)
	}
	t.Cleanup(manager.Stop)
	return manager
}

func TestGuardWakesForTrustedFaceWhileLocked(t *testing.T) {
	locker := &fakeLocker{locked: true}
	waker := &fakeWaker{}
	sink := &eventSink{}
	settings := Settings{WakeOnTrusted: true}
	newWakeManager(t, settings, Verdict{Known: 1, Faces: []FaceInfo{{Status: "known", Name: "Alice", Similarity: 0.9}}},
		locker, waker, sink)

	waitFor(t, 5*time.Second, "the trusted face must wake the display", func() bool {
		return waker.count() > 0
	})
	time.Sleep(400 * time.Millisecond)
	if got := waker.count(); got != 1 {
		t.Fatalf("one lock episode must wake once, got %d", got)
	}
	if !waker.lastReveal() {
		t.Fatalf("a confirmed locked screen must wake with the unlock prompt")
	}
	events := sink.snapshot()
	found := false
	for _, event := range events {
		if event.Kind == "wake" && event.Reason == "wake_on_trusted" {
			found = true
		}
	}
	if !found {
		t.Fatalf("wake must be audited: %+v", events)
	}
}

func TestGuardDoesNotWakeWhenScreenUnlocked(t *testing.T) {
	waker := &fakeWaker{}
	newWakeManager(t, Settings{WakeOnTrusted: true},
		Verdict{Known: 1, Faces: []FaceInfo{{Status: "known", Similarity: 0.9}}},
		&fakeLocker{locked: false}, waker, &eventSink{})

	time.Sleep(1500 * time.Millisecond)
	if waker.count() != 0 {
		t.Fatalf("an unlocked screen must not be woken, got %d wakes", waker.count())
	}
}

func TestGuardDoesNotWakeForStrangers(t *testing.T) {
	waker := &fakeWaker{}
	newWakeManager(t, Settings{WakeOnTrusted: true},
		Verdict{Unknown: 1, Faces: []FaceInfo{{Status: "unknown"}}},
		&fakeLocker{locked: true}, waker, &eventSink{})

	time.Sleep(1500 * time.Millisecond)
	if waker.count() != 0 {
		t.Fatalf("strangers must not wake the display, got %d wakes", waker.count())
	}
}

func TestGuardDoesNotWakeWhenDisabled(t *testing.T) {
	waker := &fakeWaker{}
	newWakeManager(t, Settings{}, Verdict{Known: 1, Faces: []FaceInfo{{Status: "known"}}},
		&fakeLocker{locked: true}, waker, &eventSink{})

	time.Sleep(1500 * time.Millisecond)
	if waker.count() != 0 {
		t.Fatalf("wake must stay off by default, got %d wakes", waker.count())
	}
}

func TestGuardWakeRequiresAnAvailableWaker(t *testing.T) {
	photo := filepath.Join(t.TempDir(), "still.jpg")
	if err := os.WriteFile(photo, []byte{1, 2, 3}, 0o644); err != nil {
		t.Fatalf("writing still picture: %v", err)
	}
	manager := New(Options{
		Settings: DefaultSettings(),
		Analyzer: staticAnalyzer(Verdict{}),
		Locker:   &fakeLocker{},
	})
	settings := DefaultSettings()
	settings.Enabled = true
	settings.Source = "image:" + photo
	settings.WakeOnTrusted = true
	err := manager.Check(settings)
	if err == nil || !strings.Contains(err.Error(), "唤醒") {
		t.Fatalf("enabling wake without a waker must fail, got %v", err)
	}

	manager = New(Options{
		Settings: DefaultSettings(),
		Analyzer: staticAnalyzer(Verdict{}),
		Locker:   &fakeLocker{},
		Waker:    &fakeWaker{},
	})
	if err := manager.Check(settings); err != nil {
		t.Fatalf("a supported platform must accept the wake setting: %v", err)
	}
}

func TestGuardWakeValidation(t *testing.T) {
	settings := DefaultSettings()
	settings.WakeDelaySeconds = 11
	if err := settings.Validate(); err == nil || !strings.Contains(err.Error(), "唤醒延迟") {
		t.Fatalf("delay must be bounded: %v", err)
	}
	settings = DefaultSettings()
	settings.WakeCooldownSeconds = 4
	if err := settings.Validate(); err == nil || !strings.Contains(err.Error(), "唤醒冷却") {
		t.Fatalf("cooldown must be bounded: %v", err)
	}
}

func TestGuardWakeSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "faces.sqlite3"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer st.Close()
	settings := DefaultSettings()
	settings.WakeOnTrusted = true
	settings.WakeDelaySeconds = 3
	settings.WakeCooldownSeconds = 90
	if err := SaveSettings(ctx, st, settings); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded := LoadSettings(ctx, st)
	if !loaded.WakeOnTrusted || loaded.WakeDelaySeconds != 3 || loaded.WakeCooldownSeconds != 90 {
		t.Fatalf("wake settings did not survive the round trip: %+v", loaded)
	}
}

func TestGuardWakeFailureIsAuditedOnce(t *testing.T) {
	waker := &fakeWaker{err: errWakeTest}
	sink := &eventSink{}
	newWakeManager(t, Settings{WakeOnTrusted: true, WakeCooldownSeconds: 5},
		Verdict{Known: 1, Faces: []FaceInfo{{Status: "known", Similarity: 0.9}}},
		&fakeLocker{locked: true}, waker, sink)

	waitFor(t, 5*time.Second, "the failed wake must be audited", func() bool {
		for _, event := range sink.snapshot() {
			if event.Kind == "wake_failed" {
				return true
			}
		}
		return false
	})
	time.Sleep(600 * time.Millisecond)
	failed := 0
	for _, event := range sink.snapshot() {
		if event.Kind == "wake_failed" {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("a broken waker must not flood the audit trail, got %d failures", failed)
	}
	if waker.count() != 0 {
		t.Fatalf("a failing waker must not count as a successful wake")
	}
}

func TestGuardManualWake(t *testing.T) {
	waker := &fakeWaker{}
	sink := &eventSink{}
	manager := New(Options{
		Settings:    DefaultSettings(),
		Analyzer:    staticAnalyzer(Verdict{}),
		Locker:      &fakeLocker{},
		Waker:       waker,
		RecordEvent: sink.record,
	})
	if err := manager.WakeDisplay(context.Background()); err != nil {
		t.Fatalf("manual wake: %v", err)
	}
	if waker.count() != 1 {
		t.Fatalf("manual wake must call the waker once, got %d", waker.count())
	}
	events := sink.snapshot()
	if len(events) != 1 || events[0].Kind != "wake" || events[0].Reason != "manual_test" {
		t.Fatalf("manual wake must be audited: %+v", events)
	}
	if waker.lastReveal() {
		t.Fatalf("an unlocked screen must wake with a harmless key, not Return")
	}

	lockedWaker := &fakeWaker{}
	lockedManager := New(Options{
		Settings: DefaultSettings(),
		Analyzer: staticAnalyzer(Verdict{}),
		Locker:   &fakeLocker{locked: true},
		Waker:    lockedWaker,
	})
	if err := lockedManager.WakeDisplay(context.Background()); err != nil {
		t.Fatalf("manual wake while locked: %v", err)
	}
	if !lockedWaker.lastReveal() {
		t.Fatalf("a locked screen must receive Return so the unlock prompt shows")
	}

	noWaker := New(Options{
		Settings: DefaultSettings(),
		Analyzer: staticAnalyzer(Verdict{}),
		Locker:   &fakeLocker{},
	})
	if err := noWaker.WakeDisplay(context.Background()); err == nil {
		t.Fatalf("manual wake without a waker must fail")
	}
}
