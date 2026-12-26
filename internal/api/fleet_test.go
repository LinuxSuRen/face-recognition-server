package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/auth"
	"github.com/LinuxSuRen/face-recognition-server/internal/fleet"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

func newFleetHarness(t *testing.T) (*fleet.Manager, *store.Store, func(string, *store.User, string) *httptest.ResponseRecorder) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mgr := fleet.NewManager(t.Context(), t.TempDir(), db, nil, 0.6)
	t.Cleanup(mgr.Close)

	mux := http.NewServeMux()
	registerFleetRoutes(mux, Deps{
		Fleet:  mgr,
		Store:  db,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	do := func(actor *store.User, method, path, body string) *httptest.ResponseRecorder {
		handler := sessionAuth(Deps{AuthEnabled: true, SessionUser: func(*http.Request) *store.User { return actor }}, mux)
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	return mgr, db, func(method string, actor *store.User, body string) *httptest.ResponseRecorder {
		return do(actor, method, "/api/v1/fleet/configuration", body)
	}
}

func TestFleetConfigurationLifecycle(t *testing.T) {
	mgr, db, call := newFleetHarness(t)
	admin, err := db.CreateUser(t.Context(), "admin", "", "", auth.AdminRole, true)
	if err != nil {
		t.Fatal(err)
	}
	user, err := db.CreateUser(t.Context(), "user", "", "", "user", true)
	if err != nil {
		t.Fatal(err)
	}

	// Disabled by default, and only admins may touch the configuration.
	w := call("GET", admin, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":false`) || !strings.Contains(w.Body.String(), `"running":false`) {
		t.Fatalf("initial config: %d %s", w.Code, w.Body)
	}
	if w := call("PUT", user, `{"enabled":true,"addr":"127.0.0.1:0"}`); w.Code != http.StatusForbidden {
		t.Fatalf("non-admin update: %d %s", w.Code, w.Body)
	}

	// Enable with an ephemeral port so the test never collides.
	w = call("PUT", admin, `{"enabled":true,"addr":"127.0.0.1:0","hosts":"localhost"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", w.Code, w.Body)
	}
	var resp fleetConfigResponse
	if json.Unmarshal(w.Body.Bytes(), &resp) != nil || !resp.Enabled || !resp.Running || resp.Listening == "" {
		t.Fatalf("enable response: %s", w.Body)
	}
	if mgr.Hub() == nil {
		t.Fatal("manager not running")
	}
	if cfg := fleet.LoadSettings(t.Context(), db); !cfg.Enabled || cfg.Addr != "127.0.0.1:0" {
		t.Fatalf("settings not persisted: %+v", cfg)
	}

	// Disable stops the listener and persists the change.
	w = call("PUT", admin, `{"enabled":false}`)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"running":true`) {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if mgr.Hub() != nil {
		t.Fatal("manager still running")
	}
	if cfg := fleet.LoadSettings(t.Context(), db); cfg.Enabled {
		t.Fatal("disabled state not persisted")
	}
}

func TestFleetConfigurationValidation(t *testing.T) {
	_, db, call := newFleetHarness(t)
	admin, err := db.CreateUser(t.Context(), "admin", "", "", auth.AdminRole, true)
	if err != nil {
		t.Fatal(err)
	}
	if w := call("PUT", admin, `{"enabled":true,"addr":"  "}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty addr: %d %s", w.Code, w.Body)
	}
	if w := call("PUT", admin, `{"enabled":true,"addr":":9444","hosts":"bad*host"}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad host: %d %s", w.Code, w.Body)
	}
}

// TestDeviceAPILiveHubResolvesManager guards against the typed-nil interface
// gotcha: a stopped manager must resolve to a nil hub so the devices list
// reports enabled=false instead of an empty but "enabled" state.
func TestDeviceAPILiveHubResolvesManager(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "devices.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mgr := fleet.NewManager(t.Context(), t.TempDir(), db, nil, 0.6)
	t.Cleanup(mgr.Close)
	api := deviceAPI{db: db, fleet: mgr}

	if api.liveHub() != nil {
		t.Fatal("stopped manager must resolve to a nil hub")
	}
	if err := mgr.Configure(fleet.Config{Enabled: true, Addr: "127.0.0.1:0"}); err != nil {
		t.Fatal(err)
	}
	if api.liveHub() == nil {
		t.Fatal("started manager must resolve to a live hub")
	}
	if err := mgr.Configure(fleet.Config{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if api.liveHub() != nil {
		t.Fatal("disabled manager must resolve back to a nil hub")
	}
}
