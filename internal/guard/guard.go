// Package guard implements the screen guard: it watches one camera,
// recognizes the faces in the newest analyzed frame, and locks the desktop
// through a local lock command or a desktop agent when an unknown person stays in
// front of it.
//
// The trigger is configurable: lock when a stranger shows up (the default),
// when nobody recognizable is in view, or when the frame has no face at all.
// The streak must last LockAfter, and a cooldown prevents lock spam. Every
// lock is recorded as an event with the frame snapshot, so an admin can audit
// why the screen locked.
package guard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/desktop"
	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/screenlock"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// Defaults for the guard configuration.
const (
	// DefaultSource is the first V4L2 camera on Linux.
	DefaultSource = "/dev/video0"
	// DefaultLockAfterSeconds is how long an unknown-only frame must persist
	// before the screen locks.
	DefaultLockAfterSeconds = 3
	// DefaultCooldownSeconds prevents lock spam while the trigger persists.
	DefaultCooldownSeconds = 30
	// TriggerUnknownFace locks when a face that belongs to nobody enrolled
	// stays in view.
	TriggerUnknownFace = "unknown_face"
	// TriggerNoKnownFace locks when no enrolled face is in view, whether the
	// frame is empty or shows strangers — "the owner left".
	TriggerNoKnownFace = "no_known_face"
	// TriggerNoFace locks only when the frame has no face at all, tolerating
	// a momentary mis-recognition while the owner still sits there.
	TriggerNoFace = "no_face"
	// DefaultTrigger keeps the original stranger-triggered behaviour.
	DefaultTrigger = TriggerUnknownFace
	// TrustModeAll trusts every enrolled employee and platform-bound face.
	TrustModeAll = "all"
	// TrustModeAllowlist trusts only the employees an admin selected.
	TrustModeAllowlist = "allowlist"
	// DefaultWakeDelaySeconds is how long a trusted face must stay in view
	// before the display is woken (default 2 s).
	DefaultWakeDelaySeconds = 2
	// DefaultWakeCooldownSeconds is the minimum gap between two wake requests.
	DefaultWakeCooldownSeconds = 30
	// DefaultAnalysisEvery paces recognition; the guard always analyzes the
	// newest frame, so a slow engine never builds a backlog.
	DefaultAnalysisEvery = 700 * time.Millisecond
	// maxAuditImage bounds the frame snapshot stored with one event; 200
	// events × 512 KiB keeps the audit trail under ~100 MiB even in the
	// worst case.
	maxAuditImage = 512 << 10
)

// Setting keys persisted in the system_settings table.
const (
	SettingEnabled   = "guard_enabled"
	SettingSource    = "guard_source"
	SettingLockAfter = "guard_lock_after_seconds"
	SettingCooldown  = "guard_cooldown_seconds"
	SettingTrigger   = "guard_trigger"
	SettingTrustMode = "guard_trust_mode"
	// SettingTrustedEmployees stores the allowlist employee ids.
	SettingTrustedEmployees = "guard_trusted_employees"
	// SettingRequireEyesOpen treats a trusted face with closed eyes as "not
	// present": resting with eyes closed arms the lock like an empty frame.
	SettingRequireEyesOpen = "guard_require_eyes_open"
	// SettingEyesIdleSeconds only applies the eyes policy after the user has
	// been idle for this long (0 = always). This keeps active use (typing,
	// scrolling) from ever locking on a noisy eye-classifier frame.
	SettingEyesIdleSeconds = "guard_eyes_idle_seconds"
	// SettingEyesConfirmSeconds is how long the eyes must stay closed before
	// the face counts as "not present".
	SettingEyesConfirmSeconds = "guard_eyes_confirm_seconds"
	// SettingWakeOnTrusted turns the display on when a trusted face shows up
	// in front of the locked screen (the session stays locked).
	// SettingPresentMultiplier extends the absence delay while somebody is
	// still in front of the camera (faces detected or scene motion).
	SettingPresentMultiplier = "guard_present_multiplier"
	// SettingTrustedGrace is the minimum time the screen stays unlocked after
	// the last trusted face, so turning the head cannot lock it.
	SettingTrustedGrace = "guard_trusted_grace_seconds"
	// SettingPersonDetection enables the whole-body detector that keeps the
	// identity attached to a person when the face is out of view.
	SettingPersonDetection = "guard_person_detection"
	// SettingPersonReid enables the re-identification appearance check that
	// tells "the same person is still here" from "somebody else took the
	// seat". When disabled, any detected body keeps the session trusted.
	SettingPersonReid = "guard_person_reid"
	// SettingReidThreshold is the minimum cosine similarity between the
	// session's recorded appearance and the body in frame to keep trust.
	SettingReidThreshold = "guard_reid_threshold"
	SettingWakeOnTrusted = "guard_wake_on_trusted"
	// SettingAutoUnlockOnTrusted requests an agent-side unlock after a live,
	// identity-matched face and body have stayed together in view.
	SettingAutoUnlockOnTrusted = "guard_auto_unlock_on_trusted"
	SettingWakeDelay           = "guard_wake_delay_seconds"
	SettingWakeCooldown        = "guard_wake_cooldown_seconds"
)

// Settings are the persisted guard preferences.
type Settings struct {
	capture          captureProfile
	Enabled          bool   `json:"enabled"`
	Source           string `json:"source"`
	LockAfterSeconds int    `json:"lock_after_seconds"`
	CooldownSeconds  int    `json:"cooldown_seconds"`
	// Trigger picks what arms the guard: unknown_face (default),
	// no_known_face or no_face.
	Trigger string `json:"trigger"`
	// TrustMode decides who counts as trusted: all enrolled people (default)
	// or only the employees in TrustedEmployeeIDs.
	TrustMode string `json:"trust_mode"`
	// TrustedEmployeeIDs is the allowlist used by TrustModeAllowlist.
	TrustedEmployeeIDs []int64 `json:"trusted_employee_ids"`
	// WakeOnTrusted turns the display back on when a trusted face appears in
	// front of the locked screen. The session stays locked.
	WakeOnTrusted bool `json:"wake_on_trusted"`
	// AutoUnlockOnTrusted asks a remote desktop agent to execute its local,
	// explicitly configured unlock integration. It is intentionally disabled by
	// default and only valid for agent sources.
	AutoUnlockOnTrusted bool `json:"auto_unlock_on_trusted"`
	// WakeDelaySeconds is how long a trusted face must stay in view before
	// the display is woken.
	WakeDelaySeconds int `json:"wake_delay_seconds"`
	// WakeCooldownSeconds is the minimum gap between two wake requests.
	WakeCooldownSeconds int `json:"wake_cooldown_seconds"`
	// RequireEyesOpen counts a trusted face with closed eyes as not present.
	// Only available when the engine loaded the eye-state classifier.
	RequireEyesOpen bool `json:"require_eyes_open"`
	// EyesIdleSeconds gates the eyes policy on input idleness (0 = always
	// apply). A user typing or scrolling is never locked by a noisy frame.
	EyesIdleSeconds int `json:"eyes_idle_seconds"`
	// EyesConfirmSeconds is how long the eyes must stay closed before the
	// face counts as not present.
	EyesConfirmSeconds int `json:"eyes_confirm_seconds"`
	// PresentMultiplier extends the absence delay while somebody is still in
	// front of the camera (a face is detected or the scene is moving). It
	// turns "the owner turned his head" into a longer grace instead of a lock.
	PresentMultiplier float64 `json:"present_multiplier"`
	// TrustedGraceSeconds is the minimum time the screen stays unlocked after
	// the last trusted face.
	TrustedGraceSeconds int `json:"trusted_grace_seconds"`
	// PersonDetection enables the whole-body detector (when the engine has
	// one) that carries the trusted-person session while the face is hidden.
	PersonDetection bool `json:"person_detection"`
	// PersonReid enables the re-identification appearance check for the
	// session; when disabled, any detected body keeps the session trusted.
	PersonReid bool `json:"person_reid"`
	// ReidThreshold is the minimum cosine similarity to keep the session's
	// recorded appearance matching the body in frame.
	ReidThreshold float64 `json:"reid_threshold"`
}

// DefaultSettings returns the defaults used before anything is configured.
func DefaultSettings() Settings {
	return Settings{
		Source:              DefaultSource,
		LockAfterSeconds:    DefaultLockAfterSeconds,
		CooldownSeconds:     DefaultCooldownSeconds,
		Trigger:             DefaultTrigger,
		TrustMode:           TrustModeAll,
		WakeDelaySeconds:    DefaultWakeDelaySeconds,
		WakeCooldownSeconds: DefaultWakeCooldownSeconds,
		EyesIdleSeconds:     60,
		EyesConfirmSeconds:  8,
		PresentMultiplier:   2,
		TrustedGraceSeconds: 10,
		PersonDetection:     true,
		PersonReid:          true,
		ReidThreshold:       0.5,
	}
}

// withDefaults fills unset fields so partial configuration stays usable.
func (s Settings) withDefaults() Settings {
	defaults := DefaultSettings()
	if strings.TrimSpace(s.Source) == "" {
		s.Source = defaults.Source
	} else {
		s.Source = strings.TrimSpace(s.Source)
	}
	if s.capture.Requested.Source != devicePath(s.Source) {
		s.capture = captureProfile{}
	}
	if s.LockAfterSeconds <= 0 {
		s.LockAfterSeconds = defaults.LockAfterSeconds
	}
	if s.CooldownSeconds <= 0 {
		s.CooldownSeconds = defaults.CooldownSeconds
	}
	if !ValidTrigger(s.Trigger) {
		s.Trigger = defaults.Trigger
	}
	if !ValidTrustMode(s.TrustMode) {
		s.TrustMode = defaults.TrustMode
	}
	if s.WakeDelaySeconds <= 0 {
		s.WakeDelaySeconds = defaults.WakeDelaySeconds
	}
	if s.WakeCooldownSeconds <= 0 {
		s.WakeCooldownSeconds = defaults.WakeCooldownSeconds
	}
	if s.EyesConfirmSeconds <= 0 {
		s.EyesConfirmSeconds = defaults.EyesConfirmSeconds
	}
	if s.PresentMultiplier <= 0 {
		s.PresentMultiplier = defaults.PresentMultiplier
	}
	if s.ReidThreshold <= 0 {
		s.ReidThreshold = defaults.ReidThreshold
	}
	// normalise the allowlist: positive, de-duplicated, stable order
	if s.TrustMode == TrustModeAllowlist {
		seen := make(map[int64]struct{}, len(s.TrustedEmployeeIDs))
		ids := make([]int64, 0, len(s.TrustedEmployeeIDs))
		for _, id := range s.TrustedEmployeeIDs {
			if id <= 0 {
				continue
			}
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
		s.TrustedEmployeeIDs = ids
	}
	return s
}

// ValidTrigger reports whether trigger is a supported trigger mode.
func ValidTrigger(trigger string) bool {
	switch trigger {
	case TriggerUnknownFace, TriggerNoKnownFace, TriggerNoFace:
		return true
	}
	return false
}

// ValidTrustMode reports whether mode is a supported trust policy.
func ValidTrustMode(mode string) bool {
	switch mode {
	case TrustModeAll, TrustModeAllowlist:
		return true
	}
	return false
}

// Validate rejects unusable configuration with user-facing copy. It also
// checks the video source eagerly, so "the picture path is wrong" or
// "ffmpeg is missing" surfaces when saving the settings instead of silently
// leaving the guard dead.
func (s Settings) Validate() error {
	normalized := s.withDefaults()
	if s.Trigger != "" && !ValidTrigger(s.Trigger) {
		return errors.New("触发条件只支持 unknown_face（出现未授信的人）、no_known_face（画面中没有授信的人）或 no_face（画面无人）")
	}
	if normalized.TrustMode == TrustModeAllowlist && len(normalized.TrustedEmployeeIDs) == 0 {
		return errors.New("信任名单为空：请至少选择一名授信员工")
	}
	if normalized.WakeDelaySeconds < 1 || normalized.WakeDelaySeconds > 10 {
		return errors.New("唤醒延迟需在 1-10 秒之间")
	}
	if normalized.WakeCooldownSeconds < 5 || normalized.WakeCooldownSeconds > 300 {
		return errors.New("唤醒冷却需在 5-300 秒之间")
	}
	if normalized.EyesIdleSeconds < 0 || normalized.EyesIdleSeconds > 3600 {
		return errors.New("眼睛判定空闲门控需在 0-3600 秒之间（0 表示始终生效）")
	}
	if normalized.EyesConfirmSeconds < 1 || normalized.EyesConfirmSeconds > 60 {
		return errors.New("闭眼确认时长需在 1-60 秒之间")
	}
	if normalized.PresentMultiplier < 1 || normalized.PresentMultiplier > 10 {
		return errors.New("在场超时倍数需在 1-10 之间")
	}
	if normalized.TrustedGraceSeconds < 0 || normalized.TrustedGraceSeconds > 120 {
		return errors.New("授信宽限期需在 0-120 秒之间")
	}
	if normalized.ReidThreshold <= 0 || normalized.ReidThreshold > 1 {
		return errors.New("外貌相似度阈值需在 0-1 之间")
	}
	if normalized.LockAfterSeconds < 1 || normalized.LockAfterSeconds > 60 {
		return errors.New("触发延迟需在 1-60 秒之间")
	}
	if normalized.CooldownSeconds < 5 || normalized.CooldownSeconds > 3600 {
		return errors.New("冷却时间需在 5-3600 秒之间")
	}
	if SourceKindOf(normalized.Source) == SourceKindAgent {
		if normalized.WakeOnTrusted || normalized.RequireEyesOpen {
			return errors.New("[FACE-4204] 远程桌面仅支持手动点亮，请关闭自动点亮和依赖本机空闲状态的闭眼判定")
		}
		if normalized.AutoUnlockOnTrusted && (!normalized.PersonDetection || !normalized.PersonReid) {
			return errors.New("自动解锁必须同时启用人体检测和外貌一致性")
		}
		_, _, err := desktop.Parse(normalized.Source)
		return err
	}
	if normalized.AutoUnlockOnTrusted {
		return errors.New("自动解锁仅支持由桌面 Agent 执行的远程视频源")
	}
	_, err := DefaultSourceFactory(normalized.Source)
	return err
}

// triggerDetail explains a lock in the language of the configured mode.
func triggerDetail(trigger string) string {
	switch trigger {
	case TriggerNoFace:
		return "画面中无人，已锁定屏幕"
	case TriggerNoKnownFace:
		return "画面中没有授信的人，已锁定屏幕"
	default:
		return "检测到未授信的人脸，已锁定屏幕"
	}
}

// lockAfter is the configured delay as a duration.
func (s Settings) lockAfter() time.Duration {
	return time.Duration(s.LockAfterSeconds) * time.Second
}

// cooldown is the configured cooldown as a duration.
func (s Settings) cooldown() time.Duration {
	return time.Duration(s.CooldownSeconds) * time.Second
}

// presentMultiplier is the absence-delay multiplier while somebody is still
// in front of the camera (1 disables the extension).
func (s Settings) presentMultiplier() float64 {
	if s.PresentMultiplier < 1 {
		return 1
	}
	return s.PresentMultiplier
}

// trustedGrace is the post-trusted-face grace as a duration.
func (s Settings) trustedGrace() time.Duration {
	if s.TrustedGraceSeconds < 0 {
		return 0
	}
	return time.Duration(s.TrustedGraceSeconds) * time.Second
}

// wakeDelay is how long a trusted face must stay in view before waking.
func (s Settings) wakeDelay() time.Duration {
	return time.Duration(s.WakeDelaySeconds) * time.Second
}

// wakeCooldown is the minimum gap between two wake requests.
func (s Settings) wakeCooldown() time.Duration {
	return time.Duration(s.WakeCooldownSeconds) * time.Second
}

// Event is one auditable guard occurrence ("lock" or "lock_failed").
type Event struct {
	Kind           string
	Reason         string
	KnownCount     int
	UnknownCount   int
	BestSimilarity float64
	Image          []byte
	ImageMimeType  string
}

// EventRecorder persists one guard event; nil disables auditing.
type EventRecorder func(ctx context.Context, event Event) error

// Options configures a Manager.
type Options struct {
	Logger   *slog.Logger
	Settings Settings
	Analyzer Analyzer
	Locker   screenlock.Locker
	// Waker lights the display back up when WakeOnTrusted is enabled; nil
	// means the platform cannot wake the screen.
	Waker screenlock.Waker
	// EyesOpenSupported reports whether the engine can classify eye state;
	// RequireEyesOpen is rejected when it cannot.
	EyesOpenSupported bool
	// EngineReady reports whether a usable inference engine is loaded right
	// now. It lets the manager start once a background model download has
	// finished without restarting the process. Defaults to Analyzer != nil.
	EngineReady   func() bool
	RecordEvent   EventRecorder
	AnalysisEvery time.Duration
	// NewSource overrides the source factory (tests).
	NewSource SourceFactory
	Agents    desktop.Agents
	// Now overrides the clock (tests).
	Now func() time.Time
}

// Manager owns the optional guard lifecycle and its latest state.
type Manager struct {
	captureMu     sync.Mutex // serializes device ownership changes; never held by a reader goroutine
	preview       *run
	previewTimer  *time.Timer
	logger        *slog.Logger
	analyzer      Analyzer
	engineReady   func() bool
	locker        screenlock.Locker
	waker         screenlock.Waker
	eyesSupported bool
	recordEvent   EventRecorder
	sourceFactory SourceFactory
	agents        desktop.Agents
	analysisEvery time.Duration
	now           func() time.Time

	mu       sync.Mutex
	settings Settings
	run      *run
}

// New creates a guard manager. Nothing is started until Start/Configure.
func New(opts Options) *Manager {
	manager := &Manager{
		logger:        opts.Logger,
		analyzer:      opts.Analyzer,
		locker:        opts.Locker,
		waker:         opts.Waker,
		eyesSupported: opts.EyesOpenSupported,
		recordEvent:   opts.RecordEvent,
		sourceFactory: opts.NewSource,
		agents:        opts.Agents,
		analysisEvery: opts.AnalysisEvery,
		now:           opts.Now,
		settings:      opts.Settings.withDefaults(),
		engineReady:   opts.EngineReady,
	}
	if manager.analysisEvery <= 0 {
		manager.analysisEvery = DefaultAnalysisEvery
	}
	if manager.now == nil {
		manager.now = time.Now
	}
	if manager.engineReady == nil {
		manager.engineReady = func() bool { return manager.analyzer != nil }
	}
	return manager
}

// Settings returns the current configuration.
func (m *Manager) Settings() Settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings
}

// Normalized returns the settings with defaults filled in.
func (s Settings) Normalized() Settings { return s.withDefaults() }

// Check reports why the guard would refuse to run with these settings. It is
// used before persisting configuration so a missing engine or lock mechanism
// surfaces as a friendly error instead of a silently dead guard.
func (m *Manager) Check(settings Settings) error {
	locker, waker, err := m.controls(settings)
	if err != nil {
		return err
	}
	if !settings.Enabled {
		return nil
	}
	if !m.engineReady() {
		return errors.New("识别引擎未加载，无法启用屏幕守护")
	}
	if locker == nil {
		return fmt.Errorf("未找到可用的锁屏命令，可设置 %s 指定", screenlock.EnvLockCommand)
	}
	if settings.WakeOnTrusted && waker == nil {
		return fmt.Errorf("当前平台不支持自动点亮屏幕，可设置 %s 指定唤醒命令", screenlock.EnvWakeCommand)
	}
	if settings.RequireEyesOpen && !m.eyesSupported {
		return errors.New("识别引擎未加载眼睛状态模型（open_closed_eye.onnx），无法启用闭眼判定")
	}
	return settings.Normalized().Validate()
}

// Configure applies new settings. A disabled guard stops; a source change
// restarts the running stream; the rest applies to the next decision.
func (m *Manager) Configure(settings Settings) error {
	m.captureMu.Lock()
	defer m.captureMu.Unlock()
	normalized := settings.withDefaults()
	if err := normalized.Validate(); err != nil {
		return err
	}
	if _, _, err := m.controls(normalized); err != nil {
		return err
	}
	// Drain the previous reader and its decisions before publishing a new target.
	if m.Settings().Source != normalized.Source {
		m.stop()
	}
	m.mu.Lock()
	previous := m.settings
	m.settings = normalized
	running := m.run != nil
	if running && !reflect.DeepEqual(previous, normalized) {
		m.run.mu.Lock()
		m.run.invalidate(m.now(), "配置变更，等待重新确认身份")
		m.run.mu.Unlock()
	}
	m.mu.Unlock()

	if !normalized.Enabled {
		m.stop()
		return nil
	}
	return m.start()
}

// Start begins guarding if it is configured, enabled and has an engine.
func (m *Manager) Start() error {
	m.captureMu.Lock()
	defer m.captureMu.Unlock()
	return m.start()
}

func (m *Manager) start() error {
	m.stopPreview()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.run != nil {
		return nil
	}
	settings := m.settings
	if !settings.Enabled {
		return errors.New("屏幕守护未启用")
	}
	if !m.engineReady() {
		return errors.New("识别引擎未加载，无法启用屏幕守护")
	}
	locker, _, err := m.controls(settings)
	if err != nil {
		return err
	}
	if locker == nil {
		return fmt.Errorf("未找到可用的锁屏命令，可设置 %s 指定", screenlock.EnvLockCommand)
	}
	if _, err := m.newSourceFactory(settings); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.launch(ctx, cancel, nil)
	return nil
}

// launch requires m.mu and captureMu. initial is an already verified stream.
func (m *Manager) launch(ctx context.Context, cancel context.CancelFunc, initial FrameSource) {
	instance := &run{
		epoch:   nextEpoch.Add(1),
		manager: m,
		cancel:  cancel,
		done:    make(chan struct{}),
		detail:  "正在启动摄像头…",
	}
	m.run = instance
	instance.start(ctx, initial)
}

// Stop stops a running guard; safe to call when stopped.
func (m *Manager) Stop() {
	m.captureMu.Lock()
	defer m.captureMu.Unlock()
	m.stop()
}

func (m *Manager) stop() {
	m.stopPreview()
	m.mu.Lock()
	instance := m.run
	m.run = nil
	m.mu.Unlock()
	if instance == nil {
		return
	}
	instance.cancel()
	<-instance.done
}

// Close stops the guard (alias for shutdown wiring).
func (m *Manager) Close() { m.Stop() }

// A remote source is the sole authority for both camera and controls. Never
// substitute local commands, even if a persisted alias has since been removed.
func (m *Manager) controls(s Settings) (screenlock.Locker, screenlock.Waker, error) {
	if SourceKindOf(s.Source) != SourceKindAgent {
		return m.locker, m.waker, nil
	}
	c, _, err := m.agents.Resolve(s.Source)
	if err != nil {
		return nil, nil, err
	}
	return c, c, nil
}

// unlockControl resolves only the remote agent unlock capability. Local
// server-side desktop controls never receive unlock requests.
func (m *Manager) unlockControl(s Settings) (interface{ Unlock(context.Context) error }, error) {
	if SourceKindOf(s.Source) != SourceKindAgent {
		return nil, nil
	}
	c, _, err := m.agents.Resolve(s.Source)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (m *Manager) Locked(ctx context.Context) (bool, bool) {
	locker, _, err := m.controls(m.Settings())
	if err != nil || locker == nil {
		return false, false
	}
	return locker.Locked(ctx)
}

// newSourceFactory resolves the factory for a source spec.
func (m *Manager) newSourceFactory(settings Settings) (SourceFactory, error) {
	if SourceKindOf(settings.Source) == SourceKindAgent {
		client, id, err := m.agents.Resolve(settings.Source)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context) (FrameSource, error) {
			frames, err := client.Stream(ctx, id)
			if err != nil {
				return nil, err
			}
			return &pipeSource{frames: frames}, nil
		}, nil
	}
	if m.sourceFactory != nil {
		return m.sourceFactory, nil
	}
	if path := devicePath(settings.Source); path != "" {
		return deviceSource(path, settings.capture)
	}
	return DefaultSourceFactory(settings.Source)
}

// ManualLock locks the screen right now (the "test lock" button) and records
// an audit event, so the mechanism can be verified without waiting for an
// unknown person to show up.
func (m *Manager) ManualLock(ctx context.Context) error {
	m.captureMu.Lock()
	defer m.captureMu.Unlock()
	locker, _, err := m.controls(m.Settings())
	if err != nil {
		return err
	}
	if locker == nil {
		return fmt.Errorf("未找到可用的锁屏命令，可设置 %s 指定", screenlock.EnvLockCommand)
	}
	reason := "manual_test"
	if err := locker.Lock(ctx); err != nil {
		m.record(Event{Kind: "lock_failed", Reason: reason})
		return err
	}
	frame, _ := m.LatestFrame()
	m.mu.Lock()
	instance := m.run
	m.mu.Unlock()
	if instance != nil {
		now := m.now()
		instance.mu.Lock()
		instance.lastLockAt = now
		instance.endTrust(now, "手动锁屏，会话结束")
		instance.lastLockReason = reason
		instance.wokenSinceLock = false
		instance.lastLockProbeAt = now
		instance.lockedState = true
		instance.lockedKnown = true
		instance.mu.Unlock()
	}
	m.record(Event{Kind: "lock", Reason: reason, Image: frame, ImageMimeType: "image/jpeg"})
	if m.logger != nil {
		m.logger.Info("[guard] manual lock requested")
	}
	return nil
}

// WakeDisplay wakes the display right now; it is the "test wake" button and
// works with the guard disabled, which is how an admin verifies the mechanism
// without locking the screen first.
func (m *Manager) WakeDisplay(ctx context.Context) error {
	m.captureMu.Lock()
	defer m.captureMu.Unlock()
	settings := m.Settings()
	locker, waker, err := m.controls(settings)
	if err != nil {
		return err
	}
	if waker == nil {
		return fmt.Errorf("当前平台不支持自动点亮屏幕，可设置 %s 指定唤醒命令", screenlock.EnvWakeCommand)
	}
	reveal := false
	if locker != nil && SourceKindOf(settings.Source) != SourceKindAgent {
		if locked, known := locker.Locked(ctx); known && locked {
			reveal = true
		}
	}
	if err := waker.Wake(ctx, reveal); err != nil {
		m.record(Event{Kind: "wake_failed", Reason: "manual_test"})
		return err
	}
	frame, _ := m.LatestFrame()
	m.record(Event{Kind: "wake", Reason: "manual_test", Image: frame, ImageMimeType: "image/jpeg"})
	if m.logger != nil {
		m.logger.Info("[guard] display woken manually", "waker", waker.Describe())
	}
	return nil
}

// LatestFrame returns the newest analyzed-or-pending camera frame.
func (m *Manager) LatestFrame() ([]byte, bool) {
	m.mu.Lock()
	instance := m.run
	m.mu.Unlock()
	if instance == nil {
		return nil, false
	}
	instance.mu.Lock()
	defer instance.mu.Unlock()
	if instance.latestJPEG == nil {
		return nil, false
	}
	frame := make([]byte, len(instance.latestJPEG))
	copy(frame, instance.latestJPEG)
	return frame, true
}

// Status is the UI projection of the guard state.
type Status struct {
	SessionInfo
	Diagnostics
	Settings
	Running           bool               `json:"running"`
	Ready             bool               `json:"ready"`
	Locker            string             `json:"locker"`
	Waker             string             `json:"waker,omitempty"`
	EyesOpenSupported bool               `json:"eyes_open_supported"`
	Detail            string             `json:"detail"`
	Faces             []FaceInfo         `json:"faces"`
	KnownFaces        int                `json:"known_faces"`
	UnknownFaces      int                `json:"unknown_faces"`
	UnusableFaces     int                `json:"unusable_faces"`
	Triggering        bool               `json:"triggering"`
	TriggeringSince   string             `json:"triggering_since,omitempty"`
	LastFrameAt       string             `json:"last_frame_at,omitempty"`
	LastAnalysisAt    string             `json:"last_analysis_at,omitempty"`
	LastLockAt        string             `json:"last_lock_at,omitempty"`
	LastLockReason    string             `json:"last_lock_reason,omitempty"`
	LastWakeAt        string             `json:"last_wake_at,omitempty"`
	LastError         string             `json:"last_error,omitempty"`
	HasFrame          bool               `json:"has_frame"`
	TrustedPresent    bool               `json:"trusted_present"`
	SessionActive     bool               `json:"session_active"`
	TrustedName       string             `json:"trusted_name"`
	ReidSimilarity    *float64           `json:"reid_similarity"`
	Present           bool               `json:"present"`
	Motion            float64            `json:"motion,omitempty"`
	Persons           []engine.PersonBox `json:"persons"`
}

// Status returns a consistent snapshot.
func (m *Manager) Status() Status {
	m.mu.Lock()
	settings := m.settings
	instance := m.run
	m.mu.Unlock()

	status := Status{Settings: settings, Faces: []FaceInfo{}}
	locker, waker, err := m.controls(settings)
	if err != nil {
		status.LastError = err.Error()
	}
	if locker != nil {
		status.Locker = locker.Describe()
	}
	if waker != nil {
		status.Waker = waker.Describe()
	}
	status.EyesOpenSupported = m.eyesSupported && SourceKindOf(settings.Source) != SourceKindAgent
	if instance == nil {
		if settings.Enabled {
			status.Detail = "已启用但未在运行：请重新保存设置以重启守护，或查看服务日志"
		} else {
			status.Detail = "屏幕守护未启用"
		}
		return status
	}
	instance.mu.Lock()
	defer instance.mu.Unlock()
	status.Running = true
	status.SessionInfo = instance.verdict.SessionInfo
	status.Diagnostics = instance.diagnostics
	status.Timeline = append([]transition{}, instance.diagnostics.Timeline...)
	status.History = append([]scoreSample{}, instance.diagnostics.History...)
	status.HasFrame = instance.latestJPEG != nil
	status.Ready = status.HasFrame && !instance.lastAnalysisAt.IsZero()
	status.Detail = instance.detail
	if instance.verdict.Faces != nil {
		status.Faces = instance.verdict.Faces
	}
	status.KnownFaces = instance.verdict.Known
	status.UnknownFaces = instance.verdict.Unknown
	status.UnusableFaces = instance.verdict.Unusable
	status.Triggering = instance.armed
	status.TriggeringSince = formatTime(instance.streakSince)
	status.LastFrameAt = formatTime(instance.lastFrameAt)
	status.LastAnalysisAt = formatTime(instance.lastAnalysisAt)
	status.LastLockAt = formatTime(instance.lastLockAt)
	status.LastLockReason = instance.lastLockReason
	status.LastWakeAt = formatTime(instance.lastWakeAt)
	status.TrustedPresent = instance.verdict.TrustedPresent
	status.SessionActive = instance.verdict.SessionActive
	status.TrustedName = instance.verdict.TrustedName
	status.ReidSimilarity = instance.verdict.ReidSimilarity
	status.Present = instance.verdict.Present
	status.Motion = instance.verdict.Motion
	status.Persons = instance.verdict.Persons
	status.LastError = instance.lastError
	return status
}

// LoadSettings reads the persisted guard configuration with defaults.
func LoadSettings(ctx context.Context, st *store.Store) Settings {
	settings := DefaultSettings()
	settings.Enabled = st.GetSettingBool(ctx, SettingEnabled, settings.Enabled)
	settings.Source = st.GetSettingString(ctx, SettingSource, settings.Source)
	settings.LockAfterSeconds = int(st.GetSettingFloat(ctx, SettingLockAfter,
		float64(settings.LockAfterSeconds)))
	settings.CooldownSeconds = int(st.GetSettingFloat(ctx, SettingCooldown,
		float64(settings.CooldownSeconds)))
	settings.Trigger = st.GetSettingString(ctx, SettingTrigger, settings.Trigger)
	settings.RequireEyesOpen = st.GetSettingBool(ctx, SettingRequireEyesOpen, settings.RequireEyesOpen)
	settings.EyesIdleSeconds = int(st.GetSettingFloat(ctx, SettingEyesIdleSeconds,
		float64(settings.EyesIdleSeconds)))
	settings.EyesConfirmSeconds = int(st.GetSettingFloat(ctx, SettingEyesConfirmSeconds,
		float64(settings.EyesConfirmSeconds)))
	settings.PresentMultiplier = st.GetSettingFloat(ctx, SettingPresentMultiplier,
		settings.PresentMultiplier)
	settings.TrustedGraceSeconds = int(st.GetSettingFloat(ctx, SettingTrustedGrace,
		float64(settings.TrustedGraceSeconds)))
	settings.PersonDetection = st.GetSettingBool(ctx, SettingPersonDetection, settings.PersonDetection)
	settings.PersonReid = st.GetSettingBool(ctx, SettingPersonReid, settings.PersonReid)
	settings.ReidThreshold = st.GetSettingFloat(ctx, SettingReidThreshold,
		settings.ReidThreshold)
	settings.WakeOnTrusted = st.GetSettingBool(ctx, SettingWakeOnTrusted, settings.WakeOnTrusted)
	settings.AutoUnlockOnTrusted = st.GetSettingBool(ctx, SettingAutoUnlockOnTrusted, settings.AutoUnlockOnTrusted)
	settings.WakeDelaySeconds = int(st.GetSettingFloat(ctx, SettingWakeDelay,
		float64(settings.WakeDelaySeconds)))
	settings.WakeCooldownSeconds = int(st.GetSettingFloat(ctx, SettingWakeCooldown,
		float64(settings.WakeCooldownSeconds)))
	if stored, err := st.GetSettings(ctx); err == nil {
		settings.loadCapture(stored[settingCamera])
		if mode, ok := stored[SettingTrustMode].(string); ok && mode != "" {
			settings.TrustMode = mode
		}
		if raw, ok := stored[SettingTrustedEmployees].([]any); ok {
			settings.TrustedEmployeeIDs = int64List(raw)
		}
	}
	return settings.withDefaults()
}

// SaveSettings persists the guard configuration.
func SaveSettings(ctx context.Context, st *store.Store, settings Settings) error {
	return st.UpdateSettings(ctx, store.Settings{
		settingCamera:              settings.capture,
		SettingEnabled:             settings.Enabled,
		SettingSource:              settings.Source,
		SettingLockAfter:           float64(settings.LockAfterSeconds),
		SettingCooldown:            float64(settings.CooldownSeconds),
		SettingTrigger:             settings.Trigger,
		SettingTrustMode:           settings.TrustMode,
		SettingRequireEyesOpen:     settings.RequireEyesOpen,
		SettingEyesIdleSeconds:     float64(settings.EyesIdleSeconds),
		SettingEyesConfirmSeconds:  float64(settings.EyesConfirmSeconds),
		SettingPresentMultiplier:   settings.PresentMultiplier,
		SettingTrustedGrace:        float64(settings.TrustedGraceSeconds),
		SettingPersonDetection:     settings.PersonDetection,
		SettingPersonReid:          settings.PersonReid,
		SettingReidThreshold:       settings.ReidThreshold,
		SettingWakeOnTrusted:       settings.WakeOnTrusted,
		SettingAutoUnlockOnTrusted: settings.AutoUnlockOnTrusted,
		SettingWakeDelay:           float64(settings.WakeDelaySeconds),
		SettingWakeCooldown:        float64(settings.WakeCooldownSeconds),
		// JSON round-trips through []any, so store the ids as a plain list
		SettingTrustedEmployees: settings.TrustedEmployeeIDs,
	})
}

// int64List converts a JSON-decoded array into employee ids.
func int64List(values []any) []int64 {
	ids := make([]int64, 0, len(values))
	for _, value := range values {
		switch typed := value.(type) {
		case float64:
			ids = append(ids, int64(typed))
		case int64:
			ids = append(ids, typed)
		case int:
			ids = append(ids, int64(typed))
		}
	}
	return ids
}

// record persists one audit event with the snapshot, tolerating a nil sink.
func (m *Manager) record(event Event) {
	if m.recordEvent == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if len(event.Image) > maxAuditImage {
		event.Image = nil
		event.ImageMimeType = ""
	}
	if err := m.recordEvent(ctx, event); err != nil && m.logger != nil {
		m.logger.Warn("[guard] recording event failed", "error", err)
	}
}

// run is one live guard stream.
type run struct {
	manager *Manager
	cancel  context.CancelFunc
	done    chan struct{}
	wg      sync.WaitGroup

	mu             sync.Mutex
	detail         string
	latestJPEG     []byte
	seq            uint64
	analyzedSeq    uint64
	epoch          uint64
	analysis       analysisContext // owned by analysisLoop
	diagnostics    Diagnostics
	previews       [4]analyzedFrame
	verdict        Verdict
	armed          bool
	lastFrameAt    time.Time
	lastAnalysisAt time.Time
	streakSince    time.Time
	lastLockAt     time.Time
	lastLockReason string
	lastWakeAt     time.Time
	// lastWakeAttemptAt throttles retries after a failed wake
	lastWakeAttemptAt time.Time
	// wake state: one wake per lock episode, debounced by the trusted-face
	// streak so a photo or a passer-by does not light the screen
	wakeStreakSince     time.Time
	wokenSinceLock      bool
	unlockStreakSince   time.Time
	unlockedSinceLock   bool
	lastUnlockAt        time.Time
	lastUnlockAttemptAt time.Time
	lastLockProbeAt     time.Time
	lockedState         bool
	lockedKnown         bool
	lastError           string
	tracker             tracker
	// frames is the recent-frame ring buffer shared with face login and the
	// camera preview; it lets the server serve the camera while the guard is
	// the only process allowed to hold the device.
	frames []frameSample
}

// start launches the reader and analysis loops.
func (r *run) start(ctx context.Context, initial FrameSource) {
	r.wg.Add(2)
	go func() {
		defer r.wg.Done()
		r.readerLoop(ctx, initial)
	}()
	go func() {
		defer r.wg.Done()
		r.analysisLoop(ctx)
	}()
	go func() {
		r.wg.Wait()
		close(r.done)
	}()
}

// setDetail updates the human readable stream state.
func (r *run) setDetail(detail string) {
	r.mu.Lock()
	r.detail = detail
	r.mu.Unlock()
}

// setError records a failure for the UI without hiding the stream state.
func (r *run) setError(message string) {
	r.mu.Lock()
	r.lastError = message
	r.mu.Unlock()
}

// readerLoop keeps the newest frame coming, reconnecting forever: a camera
// unplugged and plugged back must not silently disable the guard.
func (r *run) readerLoop(ctx context.Context, initial FrameSource) {
	remote := SourceKindOf(r.manager.Settings().Source) == SourceKindAgent
	attempt := 0
	for {
		source := initial
		initial = nil
		var err error
		if source == nil {
			if ctx.Err() != nil {
				return
			}
			var factory SourceFactory
			factory, err = r.manager.newSourceFactory(r.manager.Settings())
			if err == nil {
				source, err = factory(ctx)
			}
		}
		if err != nil {
			r.setDetail("摄像头不可用：" + err.Error())
			if !sleepBackoff(ctx, attempt) {
				return
			}
			attempt++
			continue
		}
		r.setDetail("摄像头已连接，正在等待画面")
		r.mu.Lock()
		// a fresh stream invalidates frames buffered from the previous one
		r.frames = nil
		r.mu.Unlock()
		for frame := range source.Frames() {
			now := r.manager.now()
			r.mu.Lock()
			r.latestJPEG = frame
			r.seq++
			r.lastFrameAt = now
			if !remote {
				r.frames = addSample(r.frames, frameSample{at: now, jpeg: frame})
			}
			r.mu.Unlock()
		}
		if ctx.Err() != nil {
			return
		}
		detail := "摄像头取流中断，正在重连"
		r.mu.Lock()
		r.latestJPEG = nil
		r.frames = nil
		r.invalidate(r.manager.now(), detail)
		r.mu.Unlock()
		if tail := strings.TrimSpace(source.StderrTail()); tail != "" {
			detail += "：" + firstLine(tail)
		}
		r.setDetail(detail)
		if !sleepBackoff(ctx, attempt) {
			return
		}
		attempt++
	}
}

// analysisLoop analyzes the newest frame at a fixed pace.
func (r *run) analysisLoop(ctx context.Context) {
	defer r.analysis.clear()
	ticker := time.NewTicker(r.manager.analysisEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.analyzeOnce(ctx)
		}
	}
}

// analyzeOnce runs one recognition cycle and locks when the streak matured.
func (r *run) analyzeOnce(ctx context.Context) {
	r.mu.Lock()
	if r.latestJPEG == nil || r.analyzedSeq == r.seq {
		r.mu.Unlock()
		return
	}
	frame := r.latestJPEG
	seq := r.seq
	epoch := r.epoch
	r.mu.Unlock()
	if r.analysis.epoch != epoch {
		r.analysis.clear()
		r.analysis.epoch = epoch
	}
	now := r.manager.now()
	r.analysis.at = now
	ctx = context.WithValue(ctx, analysisKey{}, &r.analysis)

	img, err := engine.DecodeImage(frame)
	if err != nil {
		r.setError("画面解码失败：" + err.Error())
		return
	}
	verdict, err := r.manager.analyzer(ctx, img)
	if err != nil {
		r.setError("识别失败：" + err.Error())
		return
	}
	settings := r.manager.Settings()
	r.mu.Lock()
	if ctx.Err() != nil || epoch != r.epoch {
		r.mu.Unlock()
		return
	}
	result := r.tracker.observeWithDwell(verdict, now,
		settings.lockAfter(), settings.cooldown(), settings.Trigger,
		dwellOptions{
			PresentMultiplier: settings.presentMultiplier(),
			TrustedGrace:      settings.trustedGrace(),
		})

	r.analyzedSeq = seq
	r.verdict = verdict
	r.publish(now, frame, img.Width, img.Height, result)
	r.lastAnalysisAt = now
	r.armed = result.Armed
	r.streakSince = r.tracker.streakSince
	r.lastError = ""
	r.detail = "守护中"
	r.mu.Unlock()

	r.maybeWake(ctx, verdict, settings, now, frame)
	r.maybeUnlock(ctx, verdict, settings, now, frame)

	if !result.Lock {
		return
	}

	locker, _, err := r.manager.controls(settings)
	if err != nil || locker == nil {
		return
	}
	if locked, known := locker.Locked(ctx); known && locked {
		r.mu.Lock()
		r.endTrust(now, "屏幕已锁定，会话结束")
		r.mu.Unlock()
		r.analysis.clear()
		r.setDetail("屏幕已锁定，跳过本次锁屏")
		return
	}
	bestSimilarity := verdict.BestUnknownSimilarity()
	if err := locker.Lock(ctx); err != nil {
		r.setError("锁屏失败：" + err.Error())
		r.manager.record(Event{
			Kind: "lock_failed", Reason: settings.Trigger,
			KnownCount: verdict.Known, UnknownCount: verdict.Unknown,
			BestSimilarity: bestSimilarity,
		})
		return
	}
	r.mu.Lock()
	r.lastLockAt = now
	r.endTrust(now, "锁屏成功，会话结束")
	r.lastLockReason = settings.Trigger
	r.detail = triggerDetail(settings.Trigger)
	// a fresh lock starts a new wake episode; the guard knows the screen is
	// locked even when the platform has no cheap probe
	r.wokenSinceLock = false
	r.unlockedSinceLock = false
	r.unlockStreakSince = time.Time{}
	r.lastLockProbeAt = now
	r.lockedState = true
	r.lockedKnown = true
	r.mu.Unlock()
	r.analysis.clear()
	r.manager.record(Event{
		Kind: "lock", Reason: settings.Trigger,
		KnownCount: verdict.Known, UnknownCount: verdict.Unknown,
		BestSimilarity: bestSimilarity,
		Image:          frame, ImageMimeType: "image/jpeg",
	})
	if r.manager.logger != nil {
		r.manager.logger.Info("[guard] screen locked",
			"trigger", settings.Trigger, "known_faces", verdict.Known,
			"unknown_faces", verdict.Unknown, "best_similarity", bestSimilarity)
	}
}

// sleepBackoff waits 1s, 2s, 4s … capped at 10s; false when canceled.
func sleepBackoff(ctx context.Context, attempt int) bool {
	if attempt > 4 {
		attempt = 4
	}
	delay := time.Second << attempt
	if delay > 10*time.Second {
		delay = 10 * time.Second
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(delay):
		return true
	}
}

// formatTime renders a timestamp for the UI, empty when unset.
func formatTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}
