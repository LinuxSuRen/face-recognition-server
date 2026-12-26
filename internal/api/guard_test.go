package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/config"
	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/guard"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// testLocker counts lock requests instead of locking the test desktop.
type testLocker struct {
	mu    sync.Mutex
	locks int
}

func (l *testLocker) Describe() string { return "test-locker" }

func (l *testLocker) Lock(context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.locks++
	return nil
}

func (l *testLocker) Locked(context.Context) (bool, bool) { return false, true }

// testWaker records wake requests instead of touching the display.
type testWaker struct {
	mu    sync.Mutex
	wakes int
}

func (w *testWaker) Describe() string { return "test-waker" }

func (w *testWaker) Wake(context.Context, bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wakes++
	return nil
}

func (l *testLocker) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.locks
}

// guardTestServer boots the router with a real store and a guard whose camera
// is a still picture, so recognition plumbing is exercised without a camera.
func guardTestServer(t *testing.T) (http.Handler, *guard.Manager, *store.Store, *testLocker, string) {
	t.Helper()
	faces, err := store.Open(filepath.Join(t.TempDir(), "faces.sqlite3"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	t.Cleanup(func() { faces.Close() })

	photo := filepath.Join(t.TempDir(), "still.png")
	if err := os.WriteFile(photo, testImagePNG(t, 32), 0o600); err != nil {
		t.Fatalf("writing still picture: %v", err)
	}
	locker := &testLocker{}
	manager := guard.New(guard.Options{
		Logger:   slog.New(slog.NewTextHandler(os.Stdout, nil)),
		Settings: guard.DefaultSettings(),
		Analyzer: func(context.Context, *engine.Image) (guard.Verdict, error) {
			return guard.Verdict{}, nil
		},
		Locker:            locker,
		Waker:             &testWaker{},
		EyesOpenSupported: true,
		RecordEvent: func(ctx context.Context, event guard.Event) error {
			_, err := faces.CreateGuardEvent(ctx, store.GuardEventInput{
				Kind: event.Kind, Reason: event.Reason,
				KnownCount: event.KnownCount, UnknownCount: event.UnknownCount,
				BestSimilarity: event.BestSimilarity,
				Image:          event.Image, ImageMimeType: event.ImageMimeType,
			})
			return err
		},
	})
	t.Cleanup(manager.Stop)
	handler := NewRouter(Deps{
		Config:      config.Config{MaxImageBytes: 10 << 20},
		Logger:      slog.New(slog.NewTextHandler(os.Stdout, nil)),
		Store:       faces,
		Guard:       manager,
		AuthEnabled: false,
	})
	return handler, manager, faces, locker, photo
}

func TestGuardStatusAndConfiguration(t *testing.T) {
	handler, manager, _, _, photo := guardTestServer(t)

	recorder := doJSON(t, handler, http.MethodGet, "/api/v1/guard/status", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var status guard.Status
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil {
		t.Fatalf("decoding status: %v", err)
	}
	if status.Running || status.Enabled {
		t.Fatalf("a fresh guard must be disabled: %+v", status)
	}
	if status.Locker != "test-locker" {
		t.Fatalf("locker = %q", status.Locker)
	}

	recorder = doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", map[string]any{
		"enabled": true, "source": "image:" + photo,
		"lock_after_seconds": 2, "cooldown_seconds": 60,
		"trigger": guard.TriggerNoKnownFace,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("enable = %d: %s", recorder.Code, recorder.Body.String())
	}
	if !manager.Settings().Enabled || manager.Settings().Source != "image:"+photo {
		t.Fatalf("settings not applied: %+v", manager.Settings())
	}
	if trigger := manager.Settings().Trigger; trigger != guard.TriggerNoKnownFace {
		t.Fatalf("trigger = %q, want %q", trigger, guard.TriggerNoKnownFace)
	}
	if trigger := manager.Status().Trigger; trigger != guard.TriggerNoKnownFace {
		t.Fatalf("status trigger = %q", trigger)
	}
	if !manager.Status().Running {
		t.Fatalf("guard must be running after enabling")
	}

	// the still picture becomes a servable frame
	deadline := time.Now().Add(3 * time.Second)
	for {
		recorder = doJSON(t, handler, http.MethodGet, "/api/v1/guard/frame", nil)
		if recorder.Code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("frame endpoint never served the camera picture: %d %s",
				recorder.Code, recorder.Body.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if contentType := recorder.Header().Get("Content-Type"); contentType != "image/jpeg" {
		t.Fatalf("frame content type = %q", contentType)
	}

	recorder = doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", map[string]any{"enabled": false})
	if recorder.Code != http.StatusOK {
		t.Fatalf("disable = %d: %s", recorder.Code, recorder.Body.String())
	}
	if manager.Status().Running {
		t.Fatalf("guard must stop when disabled")
	}
}

func TestGuardSourcesEndpointKeepsTheConfiguredSource(t *testing.T) {
	handler, manager, _, _, _ := guardTestServer(t)

	recorder := doJSON(t, handler, http.MethodGet, "/api/v1/guard/sources", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("sources = %d: %s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Current string               `json:"current"`
		Data    []guard.SourceOption `json:"data"`
		Agents  []json.RawMessage    `json:"agents"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding sources: %v", err)
	}
	if payload.Agents == nil || len(payload.Agents) != 0 {
		t.Fatalf("expected empty agents array: %s", recorder.Body.String())
	}
	if payload.Current != manager.Settings().Source {
		t.Fatalf("current = %q, settings = %q", payload.Current, manager.Settings().Source)
	}
	found := false
	for _, option := range payload.Data {
		if option.Value == payload.Current {
			found = true
		}
	}
	if !found {
		t.Fatalf("the configured source must be selectable: %+v", payload.Data)
	}
}

func TestGuardConfigurationValidation(t *testing.T) {
	handler, _, _, _, _ := guardTestServer(t)
	for _, body := range []map[string]any{
		{"enabled": true, "source": "image:/no/such/picture.jpg"},
		{"enabled": true, "lock_after_seconds": 0},
		{"enabled": true, "cooldown_seconds": 1},
		{"enabled": true, "source": ""},
		{"enabled": true, "trigger": "no_one"},
	} {
		recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", body)
		if recorder.Code != http.StatusUnprocessableEntity {
			t.Fatalf("body %v must be rejected with 422, got %d: %s",
				body, recorder.Code, recorder.Body.String())
		}
	}
}

func TestGuardManualLockAndEvents(t *testing.T) {
	handler, _, _, locker, _ := guardTestServer(t)

	recorder := doJSON(t, handler, http.MethodPost, "/api/v1/guard/lock", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("manual lock = %d: %s", recorder.Code, recorder.Body.String())
	}
	if locker.count() != 1 {
		t.Fatalf("locker calls = %d, want 1", locker.count())
	}

	recorder = doJSON(t, handler, http.MethodGet, "/api/v1/guard/events", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("events = %d: %s", recorder.Code, recorder.Body.String())
	}
	var page struct {
		Data  []store.GuardEvent `json:"data"`
		Total int                `json:"total"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatalf("decoding events: %v", err)
	}
	if page.Total != 1 || len(page.Data) != 1 {
		t.Fatalf("unexpected events page: %+v", page)
	}
	if page.Data[0].Kind != "lock" || page.Data[0].Reason != "manual_test" {
		t.Fatalf("unexpected event: %+v", page.Data[0])
	}
}

func TestDesktopControlPermissions(t *testing.T) {
	_, manager, faces, _, _ := guardTestServer(t)
	for _, tc := range []struct {
		user *store.User
		want int
	}{{nil, 401}, {&store.User{Role: "user"}, 403}, {&store.User{Role: "admin"}, 200}} {
		router := NewRouter(Deps{Guard: manager, Store: faces, AuthEnabled: true, SessionUser: func(*http.Request) *store.User { return tc.user }})
		for route, method := range map[string]string{"wake": "POST", "lock": "POST", "locked": "GET", "sources": "GET"} {
			r := doJSON(t, router, method, "/api/v1/guard/"+route, nil)
			if r.Code != tc.want {
				t.Errorf("%s: got %d, want %d", route, r.Code, tc.want)
			}
		}
	}
}

func TestGuardRoutesRequireAdminWhenAuthIsOn(t *testing.T) {
	_, _, faces, _, _ := guardTestServer(t)
	// rebuild the router with auth enabled and no session cookie
	router := NewRouter(Deps{
		Config:      config.Config{MaxImageBytes: 10 << 20},
		Logger:      slog.New(slog.NewTextHandler(os.Stdout, nil)),
		Store:       faces,
		AuthEnabled: true,
	})
	recorder := doJSON(t, router, http.MethodGet, "/api/v1/guard/status", nil)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("guard status without a session must be 401, got %d", recorder.Code)
	}
}

// TestGuardTrustConfiguration covers the admin trust allowlist: only selected
// employees count as trusted, and invalid selections are rejected.
func TestGuardTrustConfiguration(t *testing.T) {
	handler, manager, faces, _, photo := guardTestServer(t)
	ctx := context.Background()
	trusted, err := faces.CreateEmployee(ctx, "E100", "张三", "巡检班", true)
	if err != nil {
		t.Fatalf("creating trusted employee: %v", err)
	}
	disabled, err := faces.CreateEmployee(ctx, "E101", "离职", "", false)
	if err != nil {
		t.Fatalf("creating disabled employee: %v", err)
	}

	recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", map[string]any{
		"enabled":              true,
		"source":               "image:" + photo,
		"trust_mode":           "allowlist",
		"trusted_employee_ids": []any{float64(trusted.ID)},
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("allowlist configuration = %d: %s", recorder.Code, recorder.Body.String())
	}
	if manager.Settings().TrustMode != guard.TrustModeAllowlist {
		t.Fatalf("trust mode not applied: %+v", manager.Settings())
	}
	if ids := manager.Settings().TrustedEmployeeIDs; len(ids) != 1 || ids[0] != trusted.ID {
		t.Fatalf("trusted ids not applied: %v", ids)
	}
	status := decodeBody(t, recorder)
	if status["trust_mode"] != "allowlist" {
		t.Fatalf("status must expose the trust mode: %v", status)
	}

	// explicit rejections
	for _, body := range []map[string]any{
		{"enabled": true, "trust_mode": "allowlist", "trusted_employee_ids": []any{}},
		{"enabled": true, "trust_mode": "allowlist", "trusted_employee_ids": []any{float64(99999)}},
		{"enabled": true, "trust_mode": "allowlist", "trusted_employee_ids": []any{float64(disabled.ID)}},
		{"enabled": true, "trust_mode": "nobody"},
	} {
		recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", body)
		if recorder.Code != http.StatusUnprocessableEntity {
			t.Fatalf("body %v must be rejected with 422, got %d: %s",
				body, recorder.Code, recorder.Body.String())
		}
	}

	// switching back to "all" keeps the list for a later switch but trusts
	// every enrolled person again
	recorder = doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", map[string]any{
		"enabled":    true,
		"trust_mode": "all",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("trust mode all = %d: %s", recorder.Code, recorder.Body.String())
	}
	if manager.Settings().TrustMode != guard.TrustModeAll {
		t.Fatalf("trust mode all not applied: %+v", manager.Settings())
	}
}

// TestGuardWakeConfiguration covers the wake-on-trusted settings: the wake
// delay/cooldown are bounded and the status exposes the detected waker.
func TestGuardWakeConfiguration(t *testing.T) {
	handler, manager, _, _, photo := guardTestServer(t)

	recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", map[string]any{
		"enabled":               true,
		"source":                "image:" + photo,
		"wake_on_trusted":       true,
		"wake_delay_seconds":    3,
		"wake_cooldown_seconds": 45,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("wake configuration = %d: %s", recorder.Code, recorder.Body.String())
	}
	if !manager.Settings().WakeOnTrusted || manager.Settings().WakeDelaySeconds != 3 {
		t.Fatalf("wake settings not applied: %+v", manager.Settings())
	}
	status := decodeBody(t, recorder)
	if status["wake_on_trusted"] != true {
		t.Fatalf("status must expose wake_on_trusted: %v", status)
	}
	if status["waker"] != "test-waker" {
		t.Fatalf("status must expose the wake mechanism: %v", status)
	}

	for _, body := range []map[string]any{
		{"enabled": true, "wake_delay_seconds": 0},
		{"enabled": true, "wake_delay_seconds": 11},
		{"enabled": true, "wake_cooldown_seconds": 4},
		{"enabled": true, "wake_cooldown_seconds": 301},
	} {
		recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", body)
		if recorder.Code != http.StatusUnprocessableEntity {
			t.Fatalf("body %v must be rejected with 422, got %d: %s",
				body, recorder.Code, recorder.Body.String())
		}
	}
}

// TestGuardManualWake covers the "test wake" button: the API asks the waker
// to light the display and reports success.
func TestGuardManualWake(t *testing.T) {
	handler, _, _, _, _ := guardTestServer(t)
	recorder := doJSON(t, handler, http.MethodPost, "/api/v1/guard/wake", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("manual wake = %d: %s", recorder.Code, recorder.Body.String())
	}
	payload := decodeBody(t, recorder)
	if payload["woke"] != true {
		t.Fatalf("manual wake response = %v", payload)
	}
}

// TestGuardRequireEyesOpenConfiguration covers the resting-eyes policy toggle.
func TestGuardRequireEyesOpenConfiguration(t *testing.T) {
	handler, manager, _, _, photo := guardTestServer(t)
	recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", map[string]any{
		"enabled":              true,
		"source":               "image:" + photo,
		"require_eyes_open":    true,
		"eyes_idle_seconds":    90,
		"eyes_confirm_seconds": 10,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("require_eyes_open configuration = %d: %s", recorder.Code, recorder.Body.String())
	}
	if !manager.Settings().RequireEyesOpen {
		t.Fatalf("require_eyes_open not applied: %+v", manager.Settings())
	}
	status := decodeBody(t, recorder)
	if status["require_eyes_open"] != true || status["eyes_open_supported"] != true ||
		status["eyes_idle_seconds"].(float64) != 90 || status["eyes_confirm_seconds"].(float64) != 10 {
		t.Fatalf("status must expose the eyes policy and support: %v", status)
	}
}

// TestGuardEyesTuningValidation rejects out-of-range eye policy knobs.
func TestGuardEyesTuningValidation(t *testing.T) {
	handler, _, _, _, photo := guardTestServer(t)
	for name, payload := range map[string]map[string]any{
		"negative idle":    {"eyes_idle_seconds": -1},
		"too long idle":    {"eyes_idle_seconds": 3601},
		"too long confirm": {"eyes_confirm_seconds": 61},
	} {
		body := map[string]any{
			"enabled":           true,
			"source":            "image:" + photo,
			"trigger":           "no_known_face",
			"require_eyes_open": true,
		}
		for key, value := range payload {
			body[key] = value
		}
		recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", body)
		if recorder.Code != http.StatusUnprocessableEntity && recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 422", name, recorder.Code)
		}
	}
}

// TestGuardPresenceTimeoutConfiguration covers the presence-aware dwell knobs.
func TestGuardPresenceTimeoutConfiguration(t *testing.T) {
	handler, _, _, _, photo := guardTestServer(t)
	recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", map[string]any{
		"enabled":               true,
		"source":                "image:" + photo,
		"trigger":               "no_known_face",
		"present_multiplier":    3.5,
		"trusted_grace_seconds": 25,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("presence configuration = %d: %s", recorder.Code, recorder.Body.String())
	}
	status := decodeBody(t, recorder)
	if status["present_multiplier"].(float64) != 3.5 || status["trusted_grace_seconds"].(float64) != 25 {
		t.Fatalf("status must expose the presence knobs: %v", status)
	}
	for name, payload := range map[string]map[string]any{
		"multiplier too small": {"present_multiplier": 0.5},
		"multiplier too big":   {"present_multiplier": 11},
		"grace too big":        {"trusted_grace_seconds": 121},
		"negative grace":       {"trusted_grace_seconds": -1},
	} {
		body := map[string]any{
			"enabled": true,
			"source":  "image:" + photo,
			"trigger": "no_known_face",
		}
		for key, value := range payload {
			body[key] = value
		}
		recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", body)
		if recorder.Code != http.StatusUnprocessableEntity && recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 422", name, recorder.Code)
		}
	}
}

// TestGuardPersonManagementConfiguration covers the person-management knobs.
func TestGuardPersonManagementConfiguration(t *testing.T) {
	handler, _, _, _, photo := guardTestServer(t)
	recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", map[string]any{
		"enabled":          true,
		"source":           "image:" + photo,
		"trigger":          "no_known_face",
		"person_detection": true,
		"person_reid":      true,
		"reid_threshold":   0.8,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("person-management configuration = %d: %s", recorder.Code, recorder.Body.String())
	}
	status := decodeBody(t, recorder)
	if status["person_detection"] != true ||
		status["person_reid"] != true ||
		status["reid_threshold"].(float64) != 0.8 {
		t.Fatalf("status must expose the person-management knobs: %v", status)
	}
	for name, payload := range map[string]map[string]any{
		"reid above range": {"reid_threshold": 1.1},
	} {
		body := map[string]any{
			"enabled": true,
			"source":  "image:" + photo,
			"trigger": "no_known_face",
		}
		for key, value := range payload {
			body[key] = value
		}
		recorder := doJSON(t, handler, http.MethodPut, "/api/v1/guard/configuration", body)
		if recorder.Code != http.StatusUnprocessableEntity && recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 422", name, recorder.Code)
		}
	}
}
