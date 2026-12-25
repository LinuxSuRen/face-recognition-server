package api

import (
	"fmt"
	"github.com/LinuxSuRen/face-recognition-server/internal/auth"
	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmployeeFaceLogin(t *testing.T) {
	ctx := t.Context()
	fake := &fakeEngine{faces: []engine.ExtractedFace{goodFace()}}
	h := newAuthHarness(t, fake)
	hash, err := auth.HashPassword("test-account")
	if err != nil {
		t.Fatal(err)
	}
	user, err := h.store.CreateUser(ctx, "member", "员工", hash, "user", true)
	if err != nil {
		t.Fatal(err)
	}
	e, err := h.store.CreateEmployee(ctx, "E018", "林一", "", true)
	if err != nil {
		t.Fatal(err)
	}
	url := fmt.Sprintf("/api/v1/users/%d/employee", user.ID)
	const search = "/api/v1/users/eligible-employees"
	body := fmt.Sprintf(`{"employee_id":%d}`, e.ID)
	request := func(method, path, payload string, status int) string {
		t.Helper()
		w := h.do(t, method, path, []byte(payload))
		if w.Code != status {
			t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	request("PUT", url, body, 401)
	h.login(t, "admin", "admin-pw")
	admin := h.cookie
	request("PUT", url, body, 409)
	if _, err = h.store.AddTemplate(ctx, e.ID, store.Enrollment{ModelVersion: fake.ModelVersion(), Embedding: goodFace().Embedding}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"林", "e01"} {
		if data := request("GET", search+"?q="+q, "", 200); !strings.Contains(data, "林一") || strings.Contains(data, "embedding") {
			t.Fatal(data)
		}
	}
	request("PUT", url, body, 204)
	request("PUT", "/api/v1/users/1/employee", body, 409)
	if data := request("GET", search, "", 200); strings.Contains(data, "林一") {
		t.Fatal(data)
	}
	for _, bad := range []string{`{}`, `{"employee_id":0}`, `{"employee_id":null} {}`, `{"employee_id":-1}`} {
		request("PUT", url, bad, 400)
	}
	if data := request("GET", "/api/v1/users", "", 200); !strings.Contains(data, "林一") {
		t.Fatal(data)
	}
	login := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, multipartRequest("/api/v1/auth/face-login", "image", tinyPNG(t), nil))
		if w.Code != want || want == 200 && (!strings.Contains(w.Body.String(), "member") || len(w.Result().Cookies()) == 0) {
			t.Fatalf("login = %d %s", w.Code, w.Body.String())
		}
	}
	login(200)
	h.login(t, "member", "test-account")
	request("GET", search, "", 403)
	request("PUT", url, `{"employee_id":null}`, 403)
	if data := request("GET", "/api/v1/me/faces", "", 200); !strings.Contains(data, `"can_bind":false`) || !strings.Contains(data, "林一") || !strings.Contains(data, `"data":[]`) {
		t.Fatal(data)
	}
	employeeURL := fmt.Sprintf("/api/v1/faces/employees/%d", e.ID)
	request("DELETE", employeeURL, "", 404)
	h.cookie = admin
	request("PATCH", employeeURL, `{"enabled":false}`, 200)
	login(401)
	request("PATCH", employeeURL, `{"enabled":true}`, 200)
	login(200)
	request("PUT", url, `{"employee_id":null}`, 204)
	login(401)
	if templates, err := h.store.ListTemplates(ctx, e.ID); err != nil || len(templates) != 1 {
		t.Fatalf("original employee samples: %v %v", templates, err)
	}
}
