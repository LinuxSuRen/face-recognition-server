package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/auth"
	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/fleet"
	"github.com/LinuxSuRen/face-recognition-server/internal/fleet/scheduler"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

type fakeDeviceHub struct {
	issued   int64
	applied  []int64
	commands []string
	err      error
}

func (h *fakeDeviceHub) Issue(_ context.Context, owner int64) (string, error) {
	h.issued = owner
	return "private-token", h.err
}
func (*fakeDeviceHub) Status(int64) fleet.Status {
	return fleet.Status{Online: true, State: "idle", Cameras: []string{"cam"}}
}
func (*fakeDeviceHub) Analysis(int64) scheduler.Analysis {
	return scheduler.Analysis{
		State: "guarding", ID: "current",
		Faces:   []scheduler.Detection{{Status: "known", Name: "张三"}},
		Persons: []engine.PersonBox{{Name: "张三"}},
	}
}
func (*fakeDeviceHub) Frame(_ int64, key string) []byte {
	if key == "current" {
		return []byte("private-image")
	}
	return nil
}
func (h *fakeDeviceHub) Apply(id int64) { h.applied = append(h.applied, id) }
func (h *fakeDeviceHub) Control(_ context.Context, id int64, action string) error {
	h.commands = append(h.commands, fmt.Sprintf("%d:%s", id, action))
	return h.err
}

func TestDevicesDisabled(t *testing.T) {
	h := newAuthHarness(t)
	if got := h.do(t, "GET", "/api/v1/devices", nil); got.Code != 401 {
		t.Fatalf("unauthenticated list: %d", got.Code)
	}
	h.login(t, "admin", "admin-pw")
	for _, handler := range []http.Handler{h.handler, NewRouter(Deps{Fleet: new(fleet.Manager)})} {
		h.handler = handler
		got := h.do(t, "GET", "/api/v1/devices", nil)
		if got.Code != 200 || strings.TrimSpace(got.Body.String()) != `{"data":[],"page":1,"total":0,"page_size":20,"enabled":false}` {
			t.Fatalf("disabled list: %d %s", got.Code, got.Body)
		}
		if got := h.do(t, "POST", "/api/v1/devices/tokens", nil); got.Code != 503 {
			t.Fatalf("disabled issue: %d %s", got.Code, got.Body)
		}
	}
}

type deviceFixture struct {
	*fakeDeviceHub
	db                         *store.Store
	owner, other, admin, actor *store.User
	handler                    http.Handler
	path                       string
}

func newDeviceFixture(t *testing.T) *deviceFixture {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "devices.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	user := func(name, role string) *store.User {
		u, err := db.CreateUser(t.Context(), name, name, "", role, true)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	f := &deviceFixture{fakeDeviceHub: new(fakeDeviceHub), db: db, owner: user("owner", "user"), other: user("other", "user"), admin: user("admin", auth.AdminRole)}
	f.actor = f.owner
	for _, u := range []*store.User{f.owner, f.other} {
		if err := db.CreateDeviceToken(t.Context(), u.ID, u.Username, time.Now().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		d, err := db.RegisterDevice(t.Context(), u.Username, u.Username+"-pc", "linux", "private-serial-"+u.Username)
		if err != nil {
			t.Fatal(err)
		}
		if u == f.owner {
			f.path = fmt.Sprintf("/%d", d.ID)
		}
	}
	mux := http.NewServeMux()
	deviceAPI{db: db, hub: f.fakeDeviceHub}.register(mux)
	f.handler = sessionAuth(Deps{AuthEnabled: true, SessionUser: func(*http.Request) *store.User { return f.actor }}, mux)
	return f
}

func (f *deviceFixture) do(t *testing.T, method, path, body string, want int, modify ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "https://face.test/api/v1/devices"+path, strings.NewReader(body))
	for _, m := range modify {
		m(r)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != want || strings.Contains(w.Body.String(), "private-serial") || strings.Contains(w.Body.String(), "private-error") {
		t.Fatalf("%s %s: want %d, got %d %s", method, path, want, w.Code, w.Body)
	}
	return w
}

const validDevicePolicy = `{"enabled":true,"camera_id":"cam","trigger":"no_face","lock_after_seconds":2,"cooldown_seconds":60,"fps":2,"wake_on_trusted":false,"trusted_user_ids":[]}`

func TestDeviceAccess(t *testing.T) {
	f := newDeviceFixture(t)
	list := func(url string, total int) []deviceRow {
		t.Helper()
		w := f.do(t, "GET", url, "", 200)
		var p struct {
			Enabled bool
			Total   int
			Data    []deviceRow
		}
		if json.Unmarshal(w.Body.Bytes(), &p) != nil || !p.Enabled || p.Total != total || p.Data == nil {
			t.Fatalf("list: %s", w.Body)
		}
		return p.Data
	}
	if rows := list("?owner_id=0", 1); len(rows) != 1 || !rows[0].Mine || !rows[0].Status.Online || rows[0].Name != "owner-pc" {
		t.Fatalf("own list: %+v", rows)
	}
	if rows := list("?page=9223372036854775807", 1); len(rows) != 0 {
		t.Fatalf("overflow: %+v", rows)
	}
	// Being trusted does not confer any management or manual control rights.
	policy := strings.Replace(validDevicePolicy, "[]", fmt.Sprintf("[%d]", f.other.ID), 1)
	f.do(t, "PUT", f.path+"/policy", policy, 200)
	for _, u := range []*store.User{f.other, f.admin} {
		f.actor = u
		f.do(t, "GET", f.path+"/events", "", 404)
		f.do(t, "POST", f.path+"/lock", "", 404)
		f.do(t, "POST", f.path+"/wake", "", 404)
		if u == f.other {
			f.do(t, "GET", f.path+"/analysis", "", 404)
			f.do(t, "GET", f.path+"/frame?analysis_id=current", "", 404)
			f.do(t, "GET", f.path+"/candidates", "", 404)
			f.do(t, "PUT", f.path+"/policy", validDevicePolicy, 404)
			f.do(t, "DELETE", f.path, "", 404)
		} else {
			// admins may view the live analysis, but never read history or
			// drive the device manually
			f.do(t, "GET", f.path+"/analysis", "", 200)
			f.do(t, "GET", f.path+"/frame?analysis_id=current", "", 200)
		}
	}
	if rows := list("?page=2&page_size=1", 2); len(rows) != 1 || rows[0].Mine || len(rows[0].Policy.TrustedUserIDs) != 1 {
		t.Fatalf("admin list: %+v", rows)
	}
	f.do(t, "PUT", f.path+"/policy", validDevicePolicy, 200)
	f.actor = f.owner
	w := f.do(t, "GET", f.path+"/events?page=3&page_size=1", "", 200)
	if !strings.Contains(w.Body.String(), `"kind":"registered"`) || !strings.Contains(w.Body.String(), `"total":3`) || strings.Contains(w.Body.String(), `"kind":"policy"`) {
		t.Fatal(w.Body)
	}
	f.do(t, "POST", f.path+"/lock", "", 200)
	f.do(t, "POST", f.path+"/wake", "{}", 200)
	f.actor = f.admin
	f.do(t, "DELETE", f.path, "", 200)
	f.actor = f.owner
	f.do(t, "POST", f.path+"/lock", "", 404)
	list("", 0)
	id := strings.TrimPrefix(f.path, "/")
	if strings.Join(f.commands, ",") != id+":lock,"+id+":wake" || fmt.Sprint(f.applied) != fmt.Sprintf("[%s %s %s]", id, id, id) {
		t.Fatalf("hub: %+v", f.fakeDeviceHub)
	}
}

func TestDeviceOwnerAnalysis(t *testing.T) {
	f := newDeviceFixture(t)
	for _, actor := range []*store.User{f.admin, f.owner} {
		f.actor = actor
		w := f.do(t, "GET", f.path+"/candidates?q=other&page_size=1", "", 200)
		if !strings.Contains(w.Body.String(), `"username":"other"`) || strings.Contains(w.Body.String(), `"role"`) {
			t.Fatal(w.Body)
		}
	}
	w := f.do(t, "GET", f.path+"/analysis", "", 200)
	if !strings.Contains(w.Body.String(), `"analysis_id":"current"`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Body)
	}
	w = f.do(t, "GET", f.path+"/frame?analysis_id=current", "", 200)
	if w.Body.String() != "private-image" || w.Header().Get("Content-Type") != "image/jpeg" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Header())
	}
	f.do(t, "GET", f.path+"/frame", "", 404)
	f.do(t, "GET", f.path+"/frame?analysis_id=expired", "", 404)
	f.do(t, "DELETE", f.path, "", 200)
	f.do(t, "GET", f.path+"/frame?analysis_id=current", "", 404)
	f.do(t, "GET", f.path+"/analysis", "", 404)
}

func TestDeviceMutationGuards(t *testing.T) {
	f := newDeviceFixture(t)
	for _, mod := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("Origin", "https://other.test") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
	} {
		f.do(t, "POST", "/tokens", "", 403, mod)
		f.do(t, "POST", f.path+"/lock", "", 403, mod)
		f.do(t, "POST", f.path+"/wake", "", 403, mod)
		f.do(t, "PUT", f.path+"/policy", validDevicePolicy, 403, mod)
		f.do(t, "DELETE", f.path, "", 403, mod)
	}
	f.do(t, "POST", "/tokens", `{"owner_id":99}`, 400)
	f.do(t, "POST", f.path+"/lock", `{"action":"wake"}`, 400)
	f.do(t, "POST", f.path+"/lock?address=example", "", 400)
	for _, body := range []string{
		validDevicePolicy + "{}", strings.Replace(validDevicePolicy, `"enabled":true,`, "", 1),
		strings.Replace(validDevicePolicy, `"cam"`, `"rtsp://remote"`, 1),
		strings.Replace(validDevicePolicy, `"fps":2`, `"fps":9`, 1),
		strings.Replace(validDevicePolicy, `[]`, `[999999]`, 1),
		strings.Replace(validDevicePolicy, `[]`, `[],"owner_id":1`, 1),
	} {
		f.do(t, "PUT", f.path+"/policy", body, 400)
	}
	f.actor = &store.User{ID: f.owner.ID, Enabled: false}
	f.do(t, "GET", "", "", 401)
	f.do(t, "POST", "/tokens", "", 401)
	if len(f.applied) != 0 || len(f.commands) != 0 || f.issued != 0 {
		t.Fatalf("unexpected side effects: %+v", f.fakeDeviceHub)
	}
}

func TestDeviceTokenAndRedaction(t *testing.T) {
	f := newDeviceFixture(t)
	local := func(r *http.Request) { r.TLS = nil; r.RemoteAddr = "127.0.0.1:1234"; r.Host = "localhost:8080" }
	f.do(t, "POST", "/tokens", "", 403, func(r *http.Request) { r.TLS = nil; r.Header.Set("X-Forwarded-Proto", "https") })
	f.do(t, "POST", "/tokens", "", 403, local, func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.4") })
	if f.issued != 0 {
		t.Fatal("issued over insecure connection")
	}
	f.do(t, "POST", "/tokens", "", 200, local)
	if f.issued != f.owner.ID {
		t.Fatal("wrong owner")
	}
	f.actor = f.admin
	w := f.do(t, "POST", "/tokens", "{}", 200)
	if f.issued != f.admin.ID || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"expires_in":600`) || !strings.Contains(w.Body.String(), `"token":"private-token"`) {
		t.Fatal(w.Body)
	}
	f.err = errors.New("private-error")
	if w := f.do(t, "POST", "/tokens", "", 500); strings.Contains(w.Body.String(), "private-token") {
		t.Fatal(w.Body)
	}
	f.actor = f.owner
	f.do(t, "POST", f.path+"/wake", "", 503)
}

func TestDeviceEmployeeCandidatesAdminOnly(t *testing.T) {
	f := newDeviceFixture(t)
	e, err := f.db.CreateEmployee(t.Context(), "E001", "张三", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.AddTemplate(t.Context(), e.ID, store.Enrollment{Embedding: []float32{1, 0}, ModelVersion: "v1"}); err != nil {
		t.Fatal(err)
	}
	// owners see accounts only
	f.actor = f.owner
	w := f.do(t, "GET", f.path+"/candidates", "", 200)
	if strings.Contains(w.Body.String(), `"kind":"employee"`) || strings.Contains(w.Body.String(), "张三") {
		t.Fatalf("owner must not see employees: %s", w.Body)
	}
	// admins see employees
	f.actor = f.admin
	w = f.do(t, "GET", f.path+"/candidates", "", 200)
	if !strings.Contains(w.Body.String(), `"kind":"employee"`) || !strings.Contains(w.Body.String(), "张三") {
		t.Fatalf("admin must see employees: %s", w.Body)
	}
	// an admin sets an employee, then a non-admin owner save must preserve it
	f.actor = f.admin
	f.do(t, "PUT", f.path+"/policy", `{"enabled":true,"camera_id":"cam","trigger":"no_face","lock_after_seconds":2,"cooldown_seconds":60,"fps":2,"wake_on_trusted":false,"trusted_user_ids":[],"trusted_employee_ids":[`+fmt.Sprint(e.ID)+`]}`, 200)
	f.actor = f.owner
	f.do(t, "PUT", f.path+"/policy", `{"enabled":true,"camera_id":"cam","trigger":"no_face","lock_after_seconds":2,"cooldown_seconds":60,"fps":2,"wake_on_trusted":false,"trusted_user_ids":[],"trusted_employee_ids":[]}`, 200)
	var deviceID int64
	fmt.Sscanf(strings.TrimPrefix(f.path, "/"), "%d", &deviceID)
	d, err := f.db.GetDevice(t.Context(), deviceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Policy.TrustedEmployeeIDs) != 1 || d.Policy.TrustedEmployeeIDs[0] != e.ID {
		t.Fatalf("owner save must preserve admin employees: %+v", d.Policy.TrustedEmployeeIDs)
	}
}

func TestDeviceAnalysisNamesAdminOnly(t *testing.T) {
	f := newDeviceFixture(t)
	f.actor = f.admin
	if w := f.do(t, "GET", f.path+"/analysis", "", 200); !strings.Contains(w.Body.String(), `"name":"张三"`) {
		t.Fatalf("admin must see names: %s", w.Body)
	}
	f.actor = f.owner
	if w := f.do(t, "GET", f.path+"/analysis", "", 200); strings.Contains(w.Body.String(), `"name":"张三"`) {
		t.Fatalf("owner must not see names: %s", w.Body)
	}
}
