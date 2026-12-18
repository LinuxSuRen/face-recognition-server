package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&strings.Builder{}, &slog.HandlerOptions{Level: slog.LevelError}))
}

func artifactFor(file string, payload []byte) Artifact {
	sum := sha256.Sum256(payload)
	return Artifact{
		File:   file,
		SHA256: hex.EncodeToString(sum[:]),
		Size:   int64(len(payload)),
	}
}

func TestEnsureDownloadsMissingArtifacts(t *testing.T) {
	payload := []byte("onnx-model-bytes")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/model.onnx" {
			http.NotFound(w, r)
			return
		}
		w.Write(payload)
	}))
	defer server.Close()

	artifact := artifactFor("model.onnx", payload)
	artifact.URL = server.URL + "/model.onnx"
	dir := t.TempDir()

	if err := ensure(context.Background(), dir, []Artifact{artifact}, quietLogger()); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "model.onnx"))
	if err != nil || string(got) != string(payload) {
		t.Fatalf("downloaded content mismatch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "model.onnx.part")); !os.IsNotExist(err) {
		t.Fatalf("partial file must be renamed away, got %v", err)
	}
}

func TestEnsureSkipsExistingFile(t *testing.T) {
	payload := []byte("already-there")
	artifact := artifactFor("model.onnx", payload)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(payload)
	}))
	defer server.Close()
	artifact.URL = server.URL + "/model.onnx"

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "model.onnx"), payload, 0o644); err != nil {
		t.Fatalf("seed model: %v", err)
	}
	if err := ensure(context.Background(), dir, []Artifact{artifact}, quietLogger()); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("existing model must not be re-downloaded, hits=%d", hits.Load())
	}
}

func TestEnsureRejectsCorruptDownload(t *testing.T) {
	payload := []byte("good-bytes")
	artifact := artifactFor("model.onnx", payload)
	artifact.SHA256 = strings.Repeat("0", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))
	defer server.Close()
	artifact.URL = server.URL + "/model.onnx"

	dir := t.TempDir()
	err := ensure(context.Background(), dir, []Artifact{artifact}, quietLogger())
	if !errors.Is(err, errIntegrity) {
		t.Fatalf("corrupt download must fail an integrity check, got %v", err)
	}
	for _, name := range []string{"model.onnx", "model.onnx.part"} {
		if _, statErr := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(statErr) {
			t.Fatalf("%s must not survive a rejected download, got %v", name, statErr)
		}
	}
}

func TestMissingTracksPinnedArtifacts(t *testing.T) {
	dir := t.TempDir()
	if got := len(Missing(dir)); got != len(Default()) {
		t.Fatalf("empty dir must report every artifact missing, got %d", got)
	}
	artifact := Default()[0]
	if err := os.WriteFile(filepath.Join(dir, artifact.File), make([]byte, artifact.Size), 0o644); err != nil {
		t.Fatalf("seed model: %v", err)
	}
	if got := len(Missing(dir)); got != len(Default())-1 {
		t.Fatalf("pinned-size file must count as present, got %d missing", got)
	}
}

// TestEnsureDownloadsDetectorFromUpstream exercises the real network path end
// to end (232 KB, the small artifact). Opt in with MODELS_NETWORK_TEST=1 so the
// unit suite stays offline.
func TestEnsureDownloadsDetectorFromUpstream(t *testing.T) {
	if os.Getenv("MODELS_NETWORK_TEST") != "1" {
		t.Skip("set MODELS_NETWORK_TEST=1 to download the detector from upstream")
	}
	dir := t.TempDir()
	if err := ensure(context.Background(), dir, Default()[:1], quietLogger()); err != nil {
		t.Fatalf("downloading the real detector: %v", err)
	}
	artifact := Default()[0]
	payload, err := os.ReadFile(filepath.Join(dir, artifact.File))
	if err != nil {
		t.Fatalf("read downloaded model: %v", err)
	}
	sum := sha256.Sum256(payload)
	if got := hex.EncodeToString(sum[:]); got != artifact.SHA256 {
		t.Fatalf("pinned digest mismatch: got %s want %s", got, artifact.SHA256)
	}
}
