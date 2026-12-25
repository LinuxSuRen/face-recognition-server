package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/auth"
	"github.com/LinuxSuRen/face-recognition-server/internal/secureweb"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

func TestHTTPSManagement(t *testing.T) {
	h := newAuthHarness(t)
	mgr := secureweb.New(t.TempDir(), nil)
	deps := Deps{Store: h.store, HTTPS: mgr, AuthEnabled: true, SessionUser: func(r *http.Request) *store.User {
		role := r.Header.Get("Test-Role")
		if role == "" {
			return nil
		}
		return &store.User{Role: role}
	}}
	handler := NewRouter(deps)
	if err := mgr.Start(t.Context(), "127.0.0.1:0", handler); err != nil {
		t.Fatal(err)
	}
	defer mgr.Close(context.Background())
	const path = "/api/v1/https/settings"
	do := func(method, path, role string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, bytes.NewReader(data))
		req.Header.Set("Test-Role", role)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: %d, expected %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec
	}
	do("GET", path, "", nil, 401)
	do("PUT", path, "user", nil, 403)
	do("GET", rootPath, "", nil, 404)
	do("PUT", path, "admin", map[string]any{"key_pem": "no-upload"}, 403)
	do("PUT", path, "admin", map[string]any{"unknown": true}, 400)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := secureweb.Config{Mode: "local", Port: ln.Addr().(*net.TCPAddr).Port, Enabled: true, KeepHTTP: true, Hosts: []string{"face.test"}}
	do("PUT", path, "admin", c, 422)
	ln.Close()
	rec := do("PUT", path, "admin", c, 200)
	var s secureweb.Status
	if json.Unmarshal(rec.Body.Bytes(), &s) != nil || !s.Active || s.CanUpload || strings.Contains(rec.Body.String(), "PRIVATE KEY") || len(s.URLs) == 0 {
		t.Fatal("unexpected HTTPS status")
	}
	cert, err := x509.ParseCertificate(do("GET", rootPath, "", nil, 200).Body.Bytes())
	if err != nil || !cert.IsCA {
		t.Fatal(err)
	}
	if body := do("GET", "/api/v1/auth/https", "", nil, 200).Body.String(); strings.Contains(body, "face.test") || !strings.Contains(body, "127.0.0.1") {
		t.Fatal(body)
	}
	do("GET", "/api/v1/https/qr?url=https://other.test", "admin", nil, 422)
	img := do("GET", "/api/v1/https/qr?url="+url.QueryEscape(s.URLs[0]), "admin", nil, 200)
	if _, err := png.Decode(img.Body); err != nil {
		t.Fatal(err)
	}
	c.KeepHTTP = false
	do("PUT", path, "admin", c, 200)
	do("POST", "/api/v1/auth/login", "", nil, 403)
	do("GET", rootPath, "", nil, 200)
	do("GET", "/api/v1/https/settings", "admin", nil, 403)
	for _, method := range []string{"GET", "HEAD"} {
		for _, page := range []string{"/", "/login", "/admin?tab=a%2Fb&view=1", "/a%2Fb"} {
			redirect := do(method, page, "", nil, http.StatusFound)
			want := "https://127.0.0.1:" + strconv.Itoa(c.Port) + page
			if got := redirect.Header().Get("Location"); got != want || redirect.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s: got %q, want uncached redirect to %q", method, got, want)
			}
		}
	}
	unknown := httptest.NewRecorder()
	handler.ServeHTTP(unknown, httptest.NewRequest("GET", "http://unknown.test/login", nil))
	if unknown.Code != http.StatusForbidden || unknown.Header().Get("Location") != "" {
		t.Fatal("redirected to an unconfigured host")
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	defer client.CloseIdleConnections()
	resp, err := client.Post("https://127.0.0.1:"+strconv.Itoa(c.Port)+"/api/v1/auth/login", "application/json", strings.NewReader(`{"username":"admin","password":"admin-pw"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	cookies := resp.Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].Name != "__Host-"+auth.SessionCookie {
		t.Fatal("missing secure session")
	}
}

func TestDirectLocalCameraSelection(t *testing.T) {
	for _, tc := range []struct {
		host, remote, forwarded string
		local                   bool
	}{
		{"localhost:8080", "127.0.0.1:1", "", true}, {"[::1]:8080", "[::1]:2", "", true}, {"face.test", "127.0.0.1:1", "", false}, {"localhost", "192.0.2.1:1", "", false}, {"127.0.0.1", "127.0.0.1:1", "192.0.2.1", false},
	} {
		r := httptest.NewRequest("GET", "http://"+tc.host+"/", nil)
		r.RemoteAddr = tc.remote
		r.Header.Set("X-Forwarded-For", tc.forwarded)
		if directLocal(r) != tc.local {
			t.Error(tc)
		}
	}
}

func TestHTTPSRecoveryOnlyOnLoopback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "https.json"), []byte("not a valid state"), 0600); err != nil {
		t.Fatal(err)
	}
	mgr := secureweb.New(dir, nil)
	handler := httpsGate(mgr, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	if err := mgr.Start(t.Context(), "127.0.0.1:0", handler); err == nil {
		t.Fatal("invalid state accepted")
	}
	defer mgr.Close(context.Background())
	for _, tc := range []struct {
		peer   string
		status int
	}{{"127.0.0.1:2000", 204}, {"192.0.2.1:2000", 403}} {
		request := httptest.NewRequest("POST", "http://localhost/api/v1/auth/login", nil)
		request.RemoteAddr = tc.peer
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request)
		if w.Code != tc.status {
			t.Fatalf("%s: %d", tc.peer, w.Code)
		}
	}
}
