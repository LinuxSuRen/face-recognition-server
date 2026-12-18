package screenlock

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectWakerHonorsOverride(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "woke")
	t.Setenv(EnvWakeCommand, "printf woke > "+marker)

	waker, err := DetectWaker()
	if err != nil {
		t.Fatalf("detect waker: %v", err)
	}
	if waker.Describe() != "自定义命令" {
		t.Fatalf("describe = %q", waker.Describe())
	}
	if err := waker.Wake(context.Background(), false); err != nil {
		t.Fatalf("wake: %v", err)
	}
	content, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("marker missing: %v", err)
	}
	if string(content) != "woke" {
		t.Fatalf("marker = %q", content)
	}
}

func TestWakeFailureCarriesCommandOutput(t *testing.T) {
	t.Setenv(EnvWakeCommand, "echo off >&2; exit 3")
	waker, err := DetectWaker()
	if err != nil {
		t.Fatalf("detect waker: %v", err)
	}
	err = waker.Wake(context.Background(), false)
	if err == nil {
		t.Fatalf("expected a wake error")
	}
	if !strings.Contains(err.Error(), "off") {
		t.Fatalf("error must carry the command output, got %v", err)
	}
}
