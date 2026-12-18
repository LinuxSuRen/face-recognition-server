package screenlock

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDetectHonorsOverride replaces the real lock with a stand-in command,
// which is exactly how CI and the E2E suite exercise the guard.
func TestDetectHonorsOverride(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "locked")
	t.Setenv(EnvLockCommand, "printf locked > "+marker)

	locker, err := Detect()
	if err != nil {
		t.Fatalf("detect: %v", err)
	}
	if locker.Describe() != "自定义命令" {
		t.Fatalf("describe = %q", locker.Describe())
	}
	if err := locker.Lock(context.Background()); err != nil {
		t.Fatalf("lock: %v", err)
	}
	content, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("marker missing: %v", err)
	}
	if string(content) != "locked" {
		t.Fatalf("marker = %q", content)
	}
	// the override carries no state probe
	if locked, known := locker.Locked(context.Background()); known || locked {
		t.Fatalf("override lock state = %v/%v, want unknown", locked, known)
	}
}

func TestLockFailureCarriesCommandOutput(t *testing.T) {
	t.Setenv(EnvLockCommand, "echo denied >&2; exit 3")
	locker, err := Detect()
	if err != nil {
		t.Fatalf("detect: %v", err)
	}
	err = locker.Lock(context.Background())
	if err == nil {
		t.Fatalf("expected a lock error")
	}
	if !strings.Contains(err.Error(), "denied") {
		t.Fatalf("error must carry the command output, got %v", err)
	}
}

func TestProbeParsesGNOMEReply(t *testing.T) {
	for _, probe := range []struct {
		name   string
		reply  string
		locked bool
	}{
		{"locked", "(true,)", true},
		{"unlocked", "(false,)", false},
		{"garbage", "something else", false},
	} {
		t.Run(probe.name, func(t *testing.T) {
			t.Setenv(EnvLockCommand, "")
			locker := &commandLocker{
				name:  "probe",
				lock:  []string{"true"},
				probe: []string{"/bin/sh", "-c", "printf '" + probe.reply + "'"},
			}
			locked, known := locker.Locked(context.Background())
			if locked != probe.locked {
				t.Fatalf("locked = %v, want %v", locked, probe.locked)
			}
			if probe.name == "garbage" {
				if known {
					t.Fatalf("garbage probe must report unknown")
				}
				return
			}
			if !known {
				t.Fatalf("probe must be known")
			}
		})
	}
}

func TestDetectReportsUnavailableWithoutMechanism(t *testing.T) {
	t.Setenv(EnvLockCommand, "")
	// Only meaningful where none of the detected tools exist; skip when the
	// host has them so the test stays portable.
	if hasCommand("gdbus") || hasCommand("loginctl") || hasCommand("xdg-screensaver") {
		t.Skip("host provides a lock mechanism")
	}
	if _, err := Detect(); err == nil {
		t.Fatalf("detect must fail without a mechanism")
	}
}
