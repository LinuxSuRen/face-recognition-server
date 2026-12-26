package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func deviceUser(t *testing.T, s *Store, name string) int64 {
	t.Helper()
	u, err := s.CreateUser(context.Background(), name, "display name", "", "user", true)
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func testDevice(t *testing.T, s *Store, owner int64, serial string) Device {
	t.Helper()
	ctx := context.Background()
	hash := "hash-" + serial
	if err := s.CreateDeviceToken(ctx, owner, hash, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	d, err := s.RegisterDevice(ctx, hash, "desktop", "linux", serial)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDeviceDefaultsAndRevocation(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	alice := deviceUser(t, s, "alice")
	d := testDevice(t, s, alice, "private-serial")
	other := testDevice(t, s, deviceUser(t, s, "bob"), "second")
	defaults := DevicePolicy{Trigger: "no_known_face", LockAfterSeconds: 3, CooldownSeconds: 30, FPS: 1, TrustedUserIDs: []int64{}}
	if d.ID == 0 || d.OwnerID != alice || d.OwnerName != "alice" || d.Revoked || !reflect.DeepEqual(d.Policy, defaults) {
		t.Fatalf("bad default device %+v", d)
	}
	raw, err := json.Marshal(d)
	if err != nil || strings.Contains(string(raw), "serial") || !strings.Contains(string(raw), `"trusted_user_ids":[]`) {
		t.Fatalf("bad JSON %s %v", raw, err)
	}
	if got, err := s.DeviceBySerial(ctx, "private-serial"); err != nil || !reflect.DeepEqual(got, d) {
		t.Fatalf("lookup %+v %v", got, err)
	}
	if got, err := s.ListDevices(ctx, alice); err != nil || !reflect.DeepEqual(got, []Device{d}) {
		t.Fatalf("owner list %+v %v", got, err)
	}
	if got, err := s.ListDevices(ctx, 0); err != nil || len(got) != 2 {
		t.Fatalf("admin list %+v %v", got, err)
	}
	if err := s.RevokeDevice(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeviceBySerial(ctx, d.Serial); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("accepted revoked serial: %v", err)
	}
	if err := s.SaveDevicePolicy(ctx, d.ID, defaults); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("revoked policy: %v", err)
	}
	if err := s.RevokeDevice(ctx, d.ID); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("duplicate revoke: %v", err)
	}
	if got, err := s.GetDevice(ctx, d.ID); err != nil || !got.Revoked {
		t.Fatalf("audit lookup %+v %v", got, err)
	}
	if got, err := s.ListDevices(ctx, 0); err != nil || !reflect.DeepEqual(got, []Device{other}) {
		t.Fatalf("revoked device listed %+v %v", got, err)
	}
	events, err := s.DeviceEvents(ctx, d.ID)
	if err != nil || len(events) != 2 || events[0].Kind != "revoked" || events[1].Kind != "registered" {
		t.Fatalf("events %+v %v", events, err)
	}
}

func TestDeviceTokenConcurrentRegistration(t *testing.T) {
	ctx := context.Background()
	// Two independent SQLite connections to exercise the claim beyond the pool lock.
	path := filepath.Join(t.TempDir(), "devices.db")
	var handles [2]*Store
	for i := range handles {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		handles[i] = s
	}
	s := handles[0]
	owner := deviceUser(t, s, "alice")
	if err := s.CreateDeviceToken(ctx, owner, "once", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 16)
	for i := 0; i < cap(results); i++ {
		go func(i int) {
			<-start
			_, err := handles[i%2].RegisterDevice(ctx, "once", "device", "linux", fmt.Sprint(i))
			results <- err
		}(i)
	}
	close(start)
	successes := 0
	for i := 0; i < cap(results); i++ {
		if err := <-results; err == nil {
			successes++
		} else if !errors.Is(err, ErrDeviceToken) {
			t.Errorf("unexpected registration error: %v", err)
		}
	}
	got, err := s.ListDevices(ctx, 0)
	if err != nil || len(got) != 1 || successes != 1 {
		t.Fatalf("%d successes, devices %+v %v", successes, got, err)
	}
}

func TestDeviceTokenExpiryAndRollback(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	owner := deviceUser(t, s, "alice")
	d := testDevice(t, s, owner, "cert")
	if err := s.CreateDeviceToken(ctx, owner, "expired", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"expired", "unknown", "hash-cert"} {
		if _, err := s.RegisterDevice(ctx, hash, "device", "linux", "other"); !errors.Is(err, ErrDeviceToken) {
			t.Errorf("hash %q: %v", hash, err)
		}
	}
	if err := s.CreateDeviceToken(ctx, owner, "new", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterDevice(ctx, "new", "device", "linux", d.Serial); err == nil {
		t.Fatal("duplicate serial accepted")
	}
	if _, err := s.RegisterDevice(ctx, "new", "device", "linux", "other"); err != nil {
		t.Fatalf("failed insert consumed token: %v", err)
	}
}

func TestDeviceDisabledAccounts(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	owner := deviceUser(t, s, "alice")
	d := testDevice(t, s, owner, "cert")
	other := testDevice(t, s, deviceUser(t, s, "bob"), "other")
	expires := time.Now().Add(time.Minute)
	if err := s.CreateDeviceToken(ctx, owner, "before", expires); err != nil {
		t.Fatal(err)
	}
	enabled := false
	if _, err := s.UpdateUser(ctx, owner, UserUpdate{Enabled: &enabled}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateDeviceToken(ctx, owner, "after", expires); !errors.Is(err, ErrDevicePolicy) {
		t.Fatalf("disabled token issue: %v", err)
	}
	if _, err := s.RegisterDevice(ctx, "before", "device", "linux", "new"); !errors.Is(err, ErrDeviceToken) {
		t.Fatalf("disabled registration: %v", err)
	}
	if _, err := s.DeviceBySerial(ctx, d.Serial); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("disabled authentication: %v", err)
	}
	if err := s.SaveDevicePolicy(ctx, d.ID, d.Policy); !errors.Is(err, ErrDevicePolicy) {
		t.Fatalf("disabled owner: %v", err)
	}
	other.Policy.TrustedUserIDs = []int64{owner}
	if err := s.SaveDevicePolicy(ctx, other.ID, other.Policy); !errors.Is(err, ErrDevicePolicy) {
		t.Fatalf("disabled trusted account: %v", err)
	}
	if err := s.RevokeDevice(ctx, d.ID); err != nil {
		t.Fatalf("admin revoke: %v", err)
	}
}

func TestDevicePolicyValidation(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	d := testDevice(t, s, deviceUser(t, s, "alice"), "cert")
	var ids []int64
	for i := 0; i < 33; i++ {
		ids = append(ids, deviceUser(t, s, fmt.Sprint(i)))
	}
	p := DevicePolicy{Enabled: true, CameraID: "cam", Trigger: "unknown_face", LockAfterSeconds: 1, CooldownSeconds: 5, FPS: 1, WakeOnTrusted: true, TrustedUserIDs: ids[:32]}
	if err := s.SaveDevicePolicy(ctx, d.ID, p); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*DevicePolicy){
		func(p *DevicePolicy) { p.Trigger = "bad" }, func(p *DevicePolicy) { p.CameraID = " " },
		func(p *DevicePolicy) { p.LockAfterSeconds = 0 }, func(p *DevicePolicy) { p.LockAfterSeconds = 61 },
		func(p *DevicePolicy) { p.CooldownSeconds = 4 }, func(p *DevicePolicy) { p.CooldownSeconds = 3601 },
		func(p *DevicePolicy) { p.FPS = 0 }, func(p *DevicePolicy) { p.FPS = 6 },
		func(p *DevicePolicy) { p.TrustedUserIDs = ids }, func(p *DevicePolicy) { p.TrustedUserIDs = []int64{d.OwnerID} },
		func(p *DevicePolicy) { p.TrustedUserIDs = []int64{ids[0], ids[0]} }, func(p *DevicePolicy) { p.TrustedUserIDs = []int64{999} },
	} {
		invalid := p
		change(&invalid)
		if err := s.SaveDevicePolicy(ctx, d.ID, invalid); !errors.Is(err, ErrDevicePolicy) {
			t.Errorf("accepted invalid policy %+v: %v", invalid, err)
		}
	}
	if got, err := s.GetDevice(ctx, d.ID); err != nil || !reflect.DeepEqual(got.Policy, p) {
		t.Fatalf("policy damaged %+v %v", got, err)
	}
	events, err := s.DeviceEvents(ctx, d.ID)
	if err != nil || len(events) != 2 || events[0].Kind != "policy" {
		t.Fatalf("audit %+v %v", events, err)
	}
	p.Trigger, p.LockAfterSeconds, p.CooldownSeconds, p.FPS, p.TrustedUserIDs = "no_face", 60, 3600, 5, nil
	if err := s.SaveDevicePolicy(ctx, d.ID, p); err != nil {
		t.Fatal(err)
	}
}

func TestDeviceAuditCapPerDevice(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	d := testDevice(t, s, deviceUser(t, s, "alice"), "cert")
	other := testDevice(t, s, d.OwnerID, "other")
	for i := 0; i < 201; i++ {
		if err := s.AddDeviceEvent(ctx, d.ID, "online"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddDeviceEvent(ctx, d.ID, "offline"); err != nil {
		t.Fatal(err)
	}
	events, err := s.DeviceEvents(ctx, d.ID)
	if err != nil || len(events) != 200 || events[0].Kind != "offline" {
		t.Fatalf("event count %d %v", len(events), err)
	}
	for i, e := range events {
		if e.DeviceID != d.ID || (i > 0 && events[i-1].ID <= e.ID) {
			t.Fatalf("bad event at %d: %+v", i, e)
		}
		if _, err := time.Parse(time.RFC3339, e.CreatedAt); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.DeviceEvents(ctx, other.ID); err != nil || len(got) != 1 || got[0].Kind != "registered" {
		t.Fatalf("other device %+v %v", got, err)
	}
}
