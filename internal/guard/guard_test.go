package guard

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// testSource replays one frame on a ticker until the context is canceled.
type testSource struct {
	frames <-chan []byte
}

func (s *testSource) Frames() <-chan []byte { return s.frames }

func (s *testSource) StderrTail() string { return "" }

// tickerSourceFactory is a fake camera: the same frame forever.
func tickerSourceFactory(frame []byte, interval time.Duration) SourceFactory {
	return func(ctx context.Context) (FrameSource, error) {
		out := make(chan []byte, 1)
		go func() {
			defer close(out)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case out <- frame:
				case <-ctx.Done():
					return
				}
				select {
				case <-ticker.C:
				case <-ctx.Done():
					return
				}
			}
		}()
		return &testSource{frames: out}, nil
	}
}

// staticAnalyzer is a fake recognition result.
func staticAnalyzer(verdict Verdict) Analyzer {
	return func(context.Context, *engine.Image) (Verdict, error) { return verdict, nil }
}

// fakeLocker records lock requests instead of touching the desktop.
type fakeLocker struct {
	mu     sync.Mutex
	locks  int
	locked bool
	err    error
}

func (l *fakeLocker) Describe() string { return "test-locker" }

func (l *fakeLocker) Lock(context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	l.locks++
	return nil
}

func (l *fakeLocker) Locked(context.Context) (bool, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.locked, true
}

func (l *fakeLocker) lockCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.locks
}

// eventSink collects audit events.
type eventSink struct {
	mu     sync.Mutex
	events []Event
}

func (s *eventSink) record(_ context.Context, event Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	return nil
}

func (s *eventSink) snapshot() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]Event, len(s.events))
	copy(result, s.events)
	return result
}

// newTestManager builds a manager with a fake camera and fake locker.
func newTestManager(t *testing.T, verdict Verdict, locker *fakeLocker, sink *eventSink) *Manager {
	t.Helper()
	return newTestManagerWith(t, Settings{}, verdict, locker, sink)
}

// newTestManagerWith is newTestManager with an explicit trigger mode.
func newTestManagerWith(t *testing.T, settings Settings, verdict Verdict, locker *fakeLocker, sink *eventSink) *Manager {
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
	return New(Options{
		Settings:      settings,
		Analyzer:      staticAnalyzer(verdict),
		Locker:        locker,
		RecordEvent:   sink.record,
		NewSource:     tickerSourceFactory(testFrame(t), 20*time.Millisecond),
		AnalysisEvery: 20 * time.Millisecond,
	})
}

// waitFor polls until the condition holds or the deadline passes.
func waitFor(t *testing.T, timeout time.Duration, message string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s (timeout %s)", message, timeout)
}

func TestManagerLocksAfterAnUnknownStreak(t *testing.T) {
	locker := &fakeLocker{}
	sink := &eventSink{}
	manager := newTestManager(t, Verdict{
		Unknown: 1,
		Faces:   []FaceInfo{{Status: "unknown", Similarity: 0.22}},
	}, locker, sink)
	defer manager.Stop()
	if err := manager.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 3*time.Second, "the guard never locked the unknown face", func() bool {
		return locker.lockCount() > 0
	})
	events := sink.snapshot()
	if len(events) == 0 || events[0].Kind != "lock" {
		t.Fatalf("a lock event must be recorded, got %+v", events)
	}
	if events[0].UnknownCount != 1 || events[0].Reason != "unknown_face" {
		t.Fatalf("unexpected event payload: %+v", events[0])
	}
	if len(events[0].Image) == 0 {
		t.Fatalf("the event must carry the frame snapshot")
	}
	status := manager.Status()
	if !status.Running || !status.Ready || !status.HasFrame {
		t.Fatalf("unexpected status: %+v", status)
	}
	if status.LastLockAt == "" {
		t.Fatalf("status must report the last lock")
	}
	waitFor(t, 2*time.Second, "the detector never reported the unknown face in status", func() bool {
		return manager.Status().UnknownFaces == 1
	})
}

func TestManagerNeverLocksForAKnownFace(t *testing.T) {
	locker := &fakeLocker{}
	sink := &eventSink{}
	manager := newTestManager(t, Verdict{
		Known: 1,
		Faces: []FaceInfo{{Status: "known", Name: "张三", Similarity: 0.78}},
	}, locker, sink)
	defer manager.Stop()
	if err := manager.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	time.Sleep(800 * time.Millisecond)
	if locker.lockCount() != 0 {
		t.Fatalf("a trusted face must never lock, got %d locks", locker.lockCount())
	}
	if len(sink.snapshot()) != 0 {
		t.Fatalf("no audit events expected, got %+v", sink.snapshot())
	}
}

func TestManagerSkipsLockOnAnAlreadyLockedScreen(t *testing.T) {
	locker := &fakeLocker{locked: true}
	sink := &eventSink{}
	manager := newTestManager(t, Verdict{Unknown: 1}, locker, sink)
	defer manager.Stop()
	if err := manager.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	time.Sleep(1800 * time.Millisecond)
	if locker.lockCount() != 0 {
		t.Fatalf("an already locked screen must not be locked again, got %d", locker.lockCount())
	}
}

func TestManagerReportsLockFailures(t *testing.T) {
	locker := &fakeLocker{err: errLockFailed}
	sink := &eventSink{}
	manager := newTestManager(t, Verdict{Unknown: 1}, locker, sink)
	defer manager.Stop()
	if err := manager.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 3*time.Second, "the failure never surfaced", func() bool {
		return strings.Contains(manager.Status().LastError, "锁屏失败")
	})
	if len(sink.snapshot()) == 0 || sink.snapshot()[0].Kind != "lock_failed" {
		t.Fatalf("a lock_failed event must be recorded, got %+v", sink.snapshot())
	}
}

func TestManagerManualLockWorksWithoutACamera(t *testing.T) {
	locker := &fakeLocker{}
	sink := &eventSink{}
	manager := New(Options{
		Settings:    DefaultSettings(),
		Analyzer:    staticAnalyzer(Verdict{}),
		Locker:      locker,
		RecordEvent: sink.record,
	})
	defer manager.Stop()
	if err := manager.ManualLock(context.Background()); err != nil {
		t.Fatalf("manual lock: %v", err)
	}
	if locker.lockCount() != 1 {
		t.Fatalf("manual lock must call the locker once, got %d", locker.lockCount())
	}
	events := sink.snapshot()
	if len(events) != 1 || events[0].Kind != "lock" || events[0].Reason != "manual_test" {
		t.Fatalf("unexpected manual event: %+v", events)
	}
}

func TestManagerRefusesToStartWithoutAnEngine(t *testing.T) {
	manager := New(Options{
		Settings: Settings{Enabled: true, Source: "image:/tmp/x.jpg"},
		Locker:   &fakeLocker{},
	})
	defer manager.Stop()
	err := manager.Start()
	if err == nil || !strings.Contains(err.Error(), "识别引擎") {
		t.Fatalf("start without an analyzer must fail with a friendly message, got %v", err)
	}
	if manager.Status().Running {
		t.Fatalf("a refused guard must not report running")
	}
}

func TestManagerStopStopsTheStream(t *testing.T) {
	locker := &fakeLocker{}
	manager := newTestManager(t, Verdict{}, locker, &eventSink{})
	if err := manager.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 2*time.Second, "status never became ready", func() bool {
		return manager.Status().Ready
	})
	manager.Stop()
	if manager.Status().Running {
		t.Fatalf("stopped guard must report not running")
	}
}

var errLockFailed = &lockError{}

type lockError struct{}

func (*lockError) Error() string { return "dbus: access denied" }

func TestManagerLocksWhenTheOwnerLeaves(t *testing.T) {
	locker := &fakeLocker{}
	sink := &eventSink{}
	manager := newTestManagerWith(t, Settings{Trigger: TriggerNoKnownFace}, Verdict{}, locker, sink)
	defer manager.Stop()
	if err := manager.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 3*time.Second, "the guard never locked an empty frame", func() bool {
		return locker.lockCount() > 0
	})
	events := sink.snapshot()
	if len(events) == 0 || events[0].Kind != "lock" || events[0].Reason != TriggerNoKnownFace {
		t.Fatalf("unexpected event payload: %+v", events)
	}
	if status := manager.Status(); status.LastLockReason != TriggerNoKnownFace {
		t.Fatalf("status reason = %q", status.LastLockReason)
	}
}

func TestManagerNoFaceModeIgnoresAStranger(t *testing.T) {
	locker := &fakeLocker{}
	sink := &eventSink{}
	manager := newTestManagerWith(t, Settings{Trigger: TriggerNoFace}, Verdict{
		Unknown: 1,
		Faces:   []FaceInfo{{Status: "unknown", Similarity: 0.2}},
	}, locker, sink)
	defer manager.Stop()
	if err := manager.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	if locker.lockCount() != 0 {
		t.Fatalf("no_face mode must ignore a stranger, got %d locks", locker.lockCount())
	}
}

func TestSettingsTriggerValidationAndDefaults(t *testing.T) {
	if err := (Settings{Trigger: "bogus"}).Validate(); err == nil {
		t.Fatalf("an unknown trigger must be rejected")
	}
	if got := (Settings{}).Normalized().Trigger; got != TriggerUnknownFace {
		t.Fatalf("default trigger = %q, want %q", got, TriggerUnknownFace)
	}
	for _, trigger := range []string{TriggerUnknownFace, TriggerNoKnownFace, TriggerNoFace} {
		if !ValidTrigger(trigger) {
			t.Fatalf("%q must be a valid trigger", trigger)
		}
	}
	if ValidTrigger("") || ValidTrigger("no_one") {
		t.Fatalf("empty or unknown triggers must be invalid")
	}
}
