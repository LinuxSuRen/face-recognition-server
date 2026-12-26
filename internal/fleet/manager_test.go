package fleet

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestManagerEnableDisable(t *testing.T) {
	ctx := context.Background()
	db := openTestStore(t)
	m := NewManager(ctx, t.TempDir(), db, nil, 0.6)
	t.Cleanup(m.Close)

	if err := m.Configure(Config{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if m.Hub() != nil || m.ListeningAddr() != "" {
		t.Fatal("manager should be stopped")
	}

	if err := m.Configure(Config{Enabled: true, Addr: "127.0.0.1:0"}); err != nil {
		t.Fatal(err)
	}
	if m.Hub() == nil || m.ListeningAddr() == "" {
		t.Fatal("manager should be running")
	}
	if got := m.Config(); !got.Enabled {
		t.Fatal("config not updated")
	}

	if err := m.Configure(Config{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if m.Hub() != nil || m.ListeningAddr() != "" {
		t.Fatal("manager did not stop")
	}
}

func TestManagerRestartOnAddrChange(t *testing.T) {
	ctx := context.Background()
	db := openTestStore(t)
	m := NewManager(ctx, t.TempDir(), db, nil, 0.6)
	t.Cleanup(m.Close)

	if err := m.Configure(Config{Enabled: true, Addr: "127.0.0.1:0", Hosts: "localhost"}); err != nil {
		t.Fatal(err)
	}
	first := m.ListeningAddr()
	if first == "" {
		t.Fatal("no listener")
	}
	// A different hosts value must tear down and rebind.
	if err := m.Configure(Config{Enabled: true, Addr: "127.0.0.1:0", Hosts: "face.example.test"}); err != nil {
		t.Fatal(err)
	}
	if m.ListeningAddr() == "" {
		t.Fatal("listener gone after restart")
	}
}

func TestManagerCheck(t *testing.T) {
	ctx := context.Background()
	m := NewManager(ctx, t.TempDir(), nil, nil, 0.6)

	if err := m.Check(Config{Enabled: true, Addr: "  "}); err == nil {
		t.Fatal("empty addr accepted")
	}
	if err := m.Check(Config{Enabled: true, Addr: ":9444", Hosts: "bad*host"}); err == nil {
		t.Fatal("wildcard host accepted")
	}
	if err := m.Check(Config{Enabled: true, Addr: ":9444", Hosts: "face.example.org,192.168.1.100"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Check(Config{Enabled: false, Addr: ""}); err != nil {
		t.Fatal(err)
	}
}

func TestFleetSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := openTestStore(t)
	want := Config{Enabled: true, Addr: ":9444", Hosts: "face.example.org"}
	if err := SaveSettings(ctx, db, want); err != nil {
		t.Fatal(err)
	}
	got := LoadSettings(ctx, db)
	if got != want {
		t.Fatalf("round trip mismatch: got %+v want %+v", got, want)
	}
}
