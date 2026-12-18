package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestBinary(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "server")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseInstallArgs(t *testing.T) {
	dir := t.TempDir()
	bin := writeTestBinary(t, dir)
	opt, err := ParseInstallArgs([]string{
		"-name", "face-test", "-scope", "system", "-user", "deploy",
		"-workdir", dir, "-bin", bin, "-addr", "127.0.0.1:8090",
		"-data", "state", "-models", "models", "-ort-lib", "lib/libonnxruntime.so",
		"-env", "FACE_RECOGNITION_AUTH=disabled", "-env", "FOO=bar",
		"-no-start", "-unit-dir", filepath.Join(dir, "units"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if opt.Name != "face-test" || opt.Scope != scopeSystem || opt.User != "deploy" || opt.Start {
		t.Fatalf("unexpected options: %+v", opt)
	}
	if opt.DataDir != filepath.Join(dir, "state") ||
		opt.ModelsDir != filepath.Join(dir, "models") ||
		opt.ORTLib != filepath.Join(dir, "lib", "libonnxruntime.so") {
		t.Fatalf("relative paths not resolved: %+v", opt)
	}
	if strings.Join(opt.Env, "|") != "FACE_RECOGNITION_AUTH=disabled|FOO=bar" {
		t.Fatalf("env = %v", opt.Env)
	}
}

func TestRenderUnit(t *testing.T) {
	base := Options{
		Name: "face", Scope: scopeUser, WorkDir: "/opt/face", Executable: "/opt/face/server",
		Addr: ":8090", DataDir: "/var/lib/face", ModelsDir: "/opt/face/models",
		ORTLib: "/opt/face/lib/libonnxruntime.so", Description: "Face Service", Start: true,
	}
	unit, err := RenderUnit(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Description=Face Service",
		"WorkingDirectory=/opt/face",
		`ExecStart="/opt/face/server"`,
		`Environment="FACE_RECOGNITION_ADDR=:8090"`,
		`Environment="FACE_RECOGNITION_DB=/var/lib/face/faces.sqlite3"`,
		`Environment="FACE_RECOGNITION_MODELS=/opt/face/models"`,
		`Environment="FACE_RECOGNITION_ORT_LIB=/opt/face/lib/libonnxruntime.so"`,
		"Restart=on-failure", "WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "User=") {
		t.Errorf("user unit must not set User=:\n%s", unit)
	}

	system := base
	system.Scope = scopeSystem
	system.User = "deploy"
	system.EnvFile = "/etc/face/face.env"
	system.Env = []string{"FACE_RECOGNITION_AUTH=disabled"}
	unit, err = RenderUnit(system)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"User=deploy", "WantedBy=multi-user.target", "EnvironmentFile=/etc/face/face.env", `Environment="FACE_RECOGNITION_AUTH=disabled"`} {
		if !strings.Contains(unit, want) {
			t.Errorf("system unit missing %q:\n%s", want, unit)
		}
	}
	if !strings.Contains(unit, `FACE_RECOGNITION_DB=/var/lib/face/faces.sqlite3`) {
		t.Errorf("system unit missing DB path:\n%s", unit)
	}
}

func TestQuote(t *testing.T) {
	if got, want := quote(`a b$%"\`), `"a b$$%%\"\\"`; got != want {
		t.Fatalf("quote = %s, want %s", got, want)
	}
	if got, err := unitPath(`/tmp/face%data`); err != nil || got != `/tmp/face%%data` {
		t.Fatalf("unitPath = %q, %v, want /tmp/face%%data", got, err)
	}
}

func TestInstallUninstall(t *testing.T) {
	dir := t.TempDir()
	unitDir := filepath.Join(dir, "units")
	bin := writeTestBinary(t, dir)
	opt := Options{
		Name: "face", Scope: scopeUser, WorkDir: dir, UnitDir: unitDir,
		Executable: bin, Addr: "127.0.0.1:8090", DataDir: filepath.Join(dir, "data"),
		ModelsDir: filepath.Join(dir, "models"), ORTLib: filepath.Join(dir, "lib", "libonnxruntime.so"),
		Description: "Face Service", Start: true,
	}
	var calls []string
	run := func(args ...string) error {
		calls = append(calls, strings.Join(args, " "))
		return nil
	}
	if err := install(opt, run); err != nil {
		t.Fatal(err)
	}
	unitPath := filepath.Join(unitDir, "face.service")
	if _, err := os.Stat(unitPath); err != nil {
		t.Fatalf("unit not written: %v", err)
	}
	if strings.Join(calls, "|") != "daemon-reload|enable face.service|start face.service" {
		t.Fatalf("install calls = %v", calls)
	}
	// A second install must not silently overwrite.
	if err := install(opt, run); err == nil || !strings.Contains(err.Error(), "-force") {
		t.Fatalf("second install error = %v", err)
	}
	calls = nil
	if err := uninstall(opt, run); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(unitPath); !os.IsNotExist(err) {
		t.Fatalf("unit still exists: %v", err)
	}
	if strings.Join(calls, "|") != "disable --now face.service|daemon-reload" {
		t.Fatalf("uninstall calls = %v", calls)
	}
}

func TestRejectInvalidNameAndEnv(t *testing.T) {
	if _, err := ParseInstallArgs([]string{"-name", "../evil"}); err == nil {
		t.Fatal("invalid name must be rejected")
	}
	if _, err := ParseInstallArgs([]string{"-env", "BADVALUE"}); err == nil {
		t.Fatal("env without '=' must be rejected")
	}
	if _, err := ParseInstallArgs([]string{"-env", "A=1\nB=2"}); err == nil {
		t.Fatal("env with newline must be rejected")
	}
}
