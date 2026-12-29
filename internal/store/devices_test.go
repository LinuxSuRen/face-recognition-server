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
	p := DevicePolicy{Enabled: true, CameraID: "cam", Trigger: "unknown_face", LockAfterSeconds: 1, CooldownSeconds: 5, FPS: 1, WakeOnTrusted: true, TrustedUserIDs: ids[:32], TrustedEmployeeIDs: []int64{}}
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

func TestDevicePolicyReidDefaultsAndValidation(t *testing.T) {
	var legacy DevicePolicy
	if !legacy.PersonDetectionEnabled() || !legacy.PersonReidEnabled() || legacy.EffectiveReidThreshold() != 0.5 {
		t.Fatal("older policies without ReID fields must default to an enabled session")
	}
	ctx := context.Background()
	s := openTestStore(t)
	d := testDevice(t, s, deviceUser(t, s, "alice"), "cert")
	detection, reid, threshold := true, false, 0.65
	p := d.Policy
	p.PersonDetection, p.PersonReid, p.ReidThreshold = &detection, &reid, &threshold
	p.Enabled, p.CameraID, p.LockAfterSeconds, p.CooldownSeconds, p.FPS, p.WakeOnTrusted = true, "cam", 1, 5, 1, true
	p.TrustedUserIDs = []int64{}
	p.TrustedEmployeeIDs = []int64{}
	if err := s.SaveDevicePolicy(ctx, d.ID, p); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetDevice(ctx, d.ID)
	if err != nil || !reflect.DeepEqual(got.Policy, p) || got.Policy.PersonReidEnabled() || got.Policy.EffectiveReidThreshold() != 0.65 {
		t.Fatalf("ReID policy round trip failed: %+v %v", got.Policy, err)
	}
	for _, bad := range []float64{0, -1, 1.1} {
		invalid := p
		value := bad
		invalid.ReidThreshold = &value
		if err := s.SaveDevicePolicy(ctx, d.ID, invalid); !errors.Is(err, ErrDevicePolicy) {
			t.Errorf("accepted ReID threshold %v: %v", bad, err)
		}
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
	decision := DeviceDecision{Trigger: "no_face", Reason: "no_face", ElapsedMS: 3050, LockAfterSeconds: 3}
	if err := s.AddDeviceDecision(ctx, d.ID, "lock", decision); err != nil {
		t.Fatal(err)
	}
	events, err := s.DeviceEvents(ctx, d.ID)
	if err != nil || len(events) != 200 || events[0].Kind != "lock" || events[0].DeviceDecision != decision {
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

func TestDeviceCandidates(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	d := testDevice(t, s, deviceUser(t, s, "owner"), "cert")
	bob := deviceUser(t, s, "Bob")
	alice, err := s.CreateUser(ctx, "alice", "小明_100%", "secret", "admin", true)
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := s.CreateUser(ctx, "private", "hidden", "", "user", false)
	if err != nil {
		t.Fatal(err)
	}
	d.Policy.TrustedUserIDs = []int64{disabled.ID, bob, 999, alice.ID}
	a := DeviceCandidate{ID: alice.ID, Username: "alice", DisplayName: "小明_100%", Kind: "account"}
	b := DeviceCandidate{ID: bob, Username: "Bob", DisplayName: "display name", Kind: "account"}
	want := []DeviceCandidate{{ID: disabled.ID, Kind: "account"}, b, {ID: 999, Kind: "account"}, a}
	for _, tc := range []struct {
		q           string
		page, total int
		data        []DeviceCandidate
	}{
		{"", 1, 2, []DeviceCandidate{a}}, {"", 2, 2, []DeviceCandidate{b}}, {"", 3, 2, []DeviceCandidate{}},
		{" oB ", 1, 1, []DeviceCandidate{b}}, {"明_", 1, 1, []DeviceCandidate{a}}, {"%", 1, 1, []DeviceCandidate{a}},
		{"hidden", 1, 0, []DeviceCandidate{}}, {"owner", 1, 0, []DeviceCandidate{}},
	} {
		data, selected, total, err := s.DeviceCandidates(ctx, d, tc.q, tc.page, 1, true)
		if err != nil || total != tc.total || !reflect.DeepEqual(data, tc.data) || !reflect.DeepEqual(selected, want) {
			t.Errorf("query %q page %d: data=%+v selected=%+v total=%d err=%v", tc.q, tc.page, data, selected, total, err)
		}
	}
	raw, err := json.Marshal(a)
	if err != nil || string(raw) != fmt.Sprintf(`{"id":%d,"username":"alice","display_name":"小明_100%%","kind":"account"}`, alice.ID) {
		t.Fatalf("candidate JSON %s %v", raw, err)
	}
}

func TestDeviceDecisionMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	open := func() *Store {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	d := testDevice(t, s, deviceUser(t, s, "owner"), "serial")
	// Restore the original four-column schema around the existing registration.
	if _, err := s.db.Exec(`ALTER TABLE device_events DROP COLUMN trigger;
 ALTER TABLE device_events DROP COLUMN reason;
 ALTER TABLE device_events DROP COLUMN elapsed_ms;
 ALTER TABLE device_events DROP COLUMN lock_after_seconds;`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	decision := DeviceDecision{Trigger: "no_known_face", Reason: "no_face", ElapsedMS: 3100, LockAfterSeconds: 3}
	if err := s.AddDeviceDecision(ctx, d.ID, "lock", decision); err != nil {
		t.Fatal(err)
	}
	if err := s.AddDeviceEvent(ctx, d.ID, "offline"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.Close()
	events, err := s.DeviceEvents(ctx, d.ID)
	if err != nil || len(events) != 3 || events[2].Kind != "registered" || events[1].DeviceDecision != decision || events[0].Kind != "offline" {
		t.Fatalf("events %+v %v", events, err)
	}
	for i, e := range events {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		fields := map[string]any{}
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if len(fields) != 8 || fields["trigger"] != "no_known_face" || fields["reason"] != "no_face" || fields["elapsed_ms"] != float64(3100) || fields["lock_after_seconds"] != float64(3) {
				t.Fatalf("decision fields %s", raw)
			}
		} else if len(fields) != 4 {
			t.Fatalf("unexpected decision data %s", raw)
		}
	}
	var columns string
	if err := s.db.QueryRow(`SELECT group_concat(name) FROM pragma_table_info('device_events')`).Scan(&columns); err != nil || columns != "id,device_id,kind,created_at,trigger,reason,elapsed_ms,lock_after_seconds" {
		t.Fatalf("unexpected audit schema %s %v", columns, err)
	}
}

func enrollEmployee(t *testing.T, s *Store, employeeNo, name string, enabled bool) *Employee {
	t.Helper()
	e, err := s.CreateEmployee(context.Background(), employeeNo, name, "", enabled)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTemplate(context.Background(), e.ID, Enrollment{Embedding: []float32{1, 0}, ModelVersion: "v1"}); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestDeviceCandidatesIncludeEmployees(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	owner := deviceUser(t, s, "owner")
	d := testDevice(t, s, owner, "cert")
	employee := enrollEmployee(t, s, "E001", "张三", true)
	bound := enrollEmployee(t, s, "E002", "李四", true)
	if err := s.SetBoundEmployee(ctx, owner, &bound.ID); err != nil {
		t.Fatal(err)
	}
	enrollEmployee(t, s, "E003", "王五", false)

	// accounts-only must exclude employees entirely
	data, selected, total, err := s.DeviceCandidates(ctx, d, "", 1, 20, true)
	if err != nil || total != 0 || len(data) != 0 || len(selected) != 0 {
		t.Fatalf("accounts-only: data=%+v total=%d err=%v", data, total, err)
	}
	// with employees, only the unbound enabled employee appears
	data, selected, total, err = s.DeviceCandidates(ctx, d, "", 1, 20, false)
	if err != nil || total != 1 || len(data) != 1 || len(selected) != 0 {
		t.Fatalf("employee candidates: data=%+v total=%d err=%v", data, total, err)
	}
	want := DeviceCandidate{ID: employee.ID, Username: "E001", DisplayName: "张三", Kind: "employee"}
	if !reflect.DeepEqual(data[0], want) {
		t.Fatalf("employee candidate = %+v, want %+v", data[0], want)
	}
	// search must not surface a bound or disabled employee
	if _, _, total, err = s.DeviceCandidates(ctx, d, "李四", 1, 20, false); err != nil || total != 0 {
		t.Fatalf("bound employee searchable: total=%d err=%v", total, err)
	}
	if _, _, total, err = s.DeviceCandidates(ctx, d, "王五", 1, 20, false); err != nil || total != 0 {
		t.Fatalf("disabled employee searchable: total=%d err=%v", total, err)
	}
	// selected returns employees with kind and preserves policy order
	d.Policy.TrustedEmployeeIDs = []int64{employee.ID}
	d.Policy.TrustedUserIDs = []int64{deviceUser(t, s, "colleague")}
	_, selected, _, err = s.DeviceCandidates(ctx, d, "", 1, 20, false)
	if err != nil || len(selected) != 2 || selected[0].Kind != "account" || selected[1].Kind != "employee" || selected[1].ID != employee.ID {
		t.Fatalf("selected split: %+v err=%v", selected, err)
	}
}

func TestDevicePolicyEmployeeValidation(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	owner := deviceUser(t, s, "owner")
	d := testDevice(t, s, owner, "cert")
	employee := enrollEmployee(t, s, "E001", "张三", true)
	bound := enrollEmployee(t, s, "E002", "李四", true)
	if err := s.SetBoundEmployee(ctx, owner, &bound.ID); err != nil {
		t.Fatal(err)
	}
	base := d.Policy
	base.Enabled, base.CameraID = true, "cam"
	base.TrustedUserIDs, base.TrustedEmployeeIDs = []int64{}, []int64{}

	p := base
	p.TrustedEmployeeIDs = []int64{employee.ID}
	if err := s.SaveDevicePolicy(ctx, d.ID, p); err != nil {
		t.Fatalf("valid unbound employee rejected: %v", err)
	}
	for _, bad := range [][]int64{{bound.ID}, {9999}} {
		p := base
		p.TrustedEmployeeIDs = bad
		if err := s.SaveDevicePolicy(ctx, d.ID, p); !errors.Is(err, ErrDevicePolicy) {
			t.Fatalf("invalid employees %v accepted: %v", bad, err)
		}
	}
	// combined account+employee cap
	ids := []int64{}
	for i := 0; i < 32; i++ {
		ids = append(ids, deviceUser(t, s, fmt.Sprint(i)))
	}
	p = base
	p.TrustedUserIDs = ids
	p.TrustedEmployeeIDs = []int64{employee.ID}
	if err := s.SaveDevicePolicy(ctx, d.ID, p); !errors.Is(err, ErrDevicePolicy) {
		t.Fatalf("33 trusted identities accepted: %v", err)
	}
}
