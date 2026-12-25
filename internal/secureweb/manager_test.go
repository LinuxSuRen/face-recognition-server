package secureweb

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func reserve(t *testing.T) (net.Listener, int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, l.Addr().(*net.TCPAddr).Port
}
func freePort(t *testing.T) int { l, p := reserve(t); l.Close(); return p }
func start(t *testing.T, dir string) *Manager {
	t.Helper()
	m := New(dir, nil)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stop" {
			if _, err := m.Apply(Config{Mode: "local", Port: m.Status().Port, KeepHTTP: true}); err != nil {
				t.Error(err)
			}
		}
		fmt.Fprint(w, "hello")
	})
	if err := m.Start(t.Context(), "127.0.0.1:0", handler); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return m
}
func request(t *testing.T, port int, root []byte, path string) *x509.Certificate {
	t.Helper()
	pool := x509.NewCertPool()
	ca, err := x509.ParseCertificate(root)
	if err != nil {
		t.Fatal(err)
	}
	pool.AddCert(ca)
	c := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: pool}}}
	r, err := c.Get("https://127.0.0.1:" + strconv.Itoa(port) + path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	data, err := io.ReadAll(r.Body)
	if err != nil || string(data) != "hello" {
		t.Fatal(string(data), err)
	}
	return r.TLS.PeerCertificates[0]
}

func TestListener(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "https")
	m := start(t, dir)
	initial := m.Status()
	if initial.Active || initial.Enabled || !initial.KeepHTTP || initial.Port != 8443 || len(m.RootDER()) != 0 {
		t.Fatal(initial)
	}
	cfg := Config{Enabled: true, Mode: "local", Port: freePort(t), Hosts: []string{"Cam.example", "10.0.0.2", "cam.example"}}
	status, err := m.Apply(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Hosts) != 5 || len(status.CAFingerprint) != 95 || !status.Active || len(status.URLs) != 3 {
		t.Fatal(status)
	}
	root := m.RootDER()
	leaf := request(t, cfg.Port, root, "/")
	for _, name := range status.Hosts {
		if err := leaf.VerifyHostname(name); err != nil {
			t.Fatal(err)
		}
	}
	if leaf.NotAfter.Sub(leaf.NotBefore) > 365*24*time.Hour {
		t.Fatal("leaf lifetime exceeds one year")
	}
	status.Hosts[0] = "changed"
	m.RootDER()[0] = 0
	if m.Status().Hosts[0] == "changed" || !bytes.Equal(m.RootDER(), root) {
		t.Fatal("mutable snapshots")
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{dir: 0700, filepath.Join(dir, filename): 0600} {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != want {
				t.Fatal(path, err)
			}
		}
	}
	// Bind failure cannot replace a working certificate or commit settings.
	_, busy := reserve(t)
	failed := cfg
	failed.Port = busy
	failed.Reissue = true
	if _, err = m.Apply(failed); err == nil {
		t.Fatal("busy port accepted")
	}
	if !leaf.Equal(request(t, cfg.Port, root, "/")) {
		t.Fatal("rollback changed certificate")
	}
	cfg.Reissue = true
	if _, err = m.Apply(cfg); err != nil {
		t.Fatal(err)
	}
	fresh := request(t, cfg.Port, root, "/")
	if leaf.Equal(fresh) {
		t.Fatal("no reissue")
	}
	if err := m.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	m = start(t, dir)
	if !fresh.Equal(request(t, cfg.Port, root, "/")) {
		t.Fatal("restart changed leaf or lost key")
	}
	cfg.Port = freePort(t)
	cfg.Reissue = false
	if _, err = m.Apply(cfg); err != nil {
		t.Fatal(err)
	}
	request(t, cfg.Port, root, "/stop")
	if m.Status().Active || len(m.RootDER()) != 0 {
		t.Fatal("stop from handler did not take effect")
	}
}

func TestCustom(t *testing.T) {
	now := time.Now()
	base := Config{Mode: "local", Port: 8443, Enabled: true, Hosts: []string{"example.test"}}
	local, _, _, err := prepare(state{}, base, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Mode: "custom", Port: 8443, Enabled: true, CertPEM: local.Local.Cert + local.CA.Cert, KeyPEM: local.Local.Key}
	uploaded, _, root, err := prepare(local, cfg, nil, now)
	if err != nil || !slices.Contains(uploaded.Hosts, "example.test") || root != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(describe(uploaded, nil))
	if bytes.Contains(data, []byte("PRIVATE")) || uploaded.KeyPEM != "" {
		t.Fatal("key exposure")
	}
	reuse := uploaded.Config
	reuse.Hosts = []string{"example.test"}
	if _, _, _, err := prepare(uploaded, reuse, nil, now); err != nil {
		t.Fatal(err)
	}
	reuse.Hosts = []string{"wrong.example"}
	if _, _, _, err := prepare(uploaded, reuse, nil, now); err == nil {
		t.Fatal("unmatched DNS accepted")
	}
	if _, _, _, err := prepare(local, cfg, nil, now.Add(365*24*time.Hour)); err == nil {
		t.Fatal("expired certificate accepted")
	}
	cfg.KeyPEM = local.CA.Key
	if _, _, _, err := prepare(local, cfg, nil, now); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("bad key pair accepted")
	}
	ca, err := pair(local.CA)
	if err != nil {
		t.Fatal(err)
	}
	wildcard, err := issue(&ca, []string{"*.example.test"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := customCertificate(wildcard, nil, now); err == nil {
		t.Fatal("wildcard requires concrete DNS")
	}
	if _, _, err := customCertificate(wildcard, []string{"ok.example.test"}, now); err != nil {
		t.Fatal(err)
	}
}

func TestRenewal(t *testing.T) {
	now := time.Now()
	s, cert, der, err := prepare(state{}, Config{Mode: "local", Port: 8443, Enabled: true}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	_, after, root, err := prepare(s, s.Config, nil, now.Add(340*24*time.Hour))
	if err != nil || after.Leaf.Equal(cert.Leaf) || !bytes.Equal(der, root) {
		t.Fatal("renewal failure", err)
	}
}

func TestValidationAndStorage(t *testing.T) {
	for _, bad := range []string{"a:80", "/tmp/key", "http://example.org", "", "a\nb", "a b", "-host", "0.0.0.0", "fe80::a%eth0", "*.test"} {
		if _, err := canonical([]string{bad}); err == nil {
			t.Fatal(bad)
		}
	}
	if got := urls("", []string{"::1"}, 8443); len(got) != 1 || got[0] != "https://[::1]:8443" {
		t.Fatal(got)
	}
	dir := t.TempDir()
	m := start(t, dir)
	port := freePort(t)
	if err := os.Mkdir(filepath.Join(dir, filename), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(Config{Enabled: true, Mode: "local", Port: port}); err == nil || m.Status().Active {
		t.Fatal("bad storage accepted")
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal("socket leaked", err)
	}
	defer l.Close()
}
