package models

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newTestArtifact builds an artifact whose bytes hash to the pinned value, and
// rewrites its URL to the given server.
func newTestArtifact(t *testing.T, file string, payload []byte, server *httptest.Server) Artifact {
	t.Helper()
	artifact := artifactFor(file, payload)
	artifact.URL = server.URL + "/" + file
	return artifact
}

func TestDownloaderStartsReadyWhenAllFilesExist(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("already-there")
	artifact := artifactFor("model.onnx", payload)
	if err := writeFile(dir, "model.onnx", payload); err != nil {
		t.Fatalf("seeding model: %v", err)
	}
	downloader := newDownloader(dir, []Artifact{artifact}, quietLogger())
	if snapshot := downloader.Snapshot(); snapshot.Status != StatusReady {
		t.Fatalf("status = %q, want ready; snapshot %+v", snapshot.Status, snapshot)
	}
	select {
	case <-downloader.Done():
	default:
		t.Fatalf("a ready downloader must be already done")
	}
}

func TestDownloaderDownloadsInBackgroundAndReportsProgress(t *testing.T) {
	payload := []byte("model-bytes-123")
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))
	defer server.Close()

	dir := t.TempDir()
	artifact := newTestArtifact(t, "model.onnx", payload, server)
	downloader := newDownloader(dir, []Artifact{artifact}, quietLogger())
	downloader.Start(context.Background())

	// the final state must be ready with the file present
	deadline := time.Now().Add(3 * time.Second)
	for {
		snapshot := downloader.Snapshot()
		if snapshot.Status == StatusReady {
			if snapshot.Done != 1 || snapshot.Total != 1 {
				t.Fatalf("ready snapshot wrong: %+v", snapshot)
			}
			if snapshot.Files[0].Written != int64(len(payload)) || snapshot.Files[0].Percent != 100 {
				t.Fatalf("file progress wrong: %+v", snapshot.Files[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("download never finished, last snapshot %+v", downloader.Snapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if snapshot := downloader.Snapshot(); snapshot.BytesWritten != int64(len(payload)) {
		t.Fatalf("bytes written = %d, want %d", snapshot.BytesWritten, len(payload))
	}
}

func TestDownloaderRecordsPerFileErrorAndContinues(t *testing.T) {
	payload := []byte("fine")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// serve the bytes; the broken artifact's wrong digest rejects it below
		w.Write(payload)
	}))
	defer server.Close()

	dir := t.TempDir()
	good := newTestArtifact(t, "good.onnx", payload, server)
	broken := newTestArtifact(t, "broken.onnx", payload, server)
	// a wrong digest is a permanent, non-retryable failure: the download
	// completes but the integrity check rejects it immediately
	broken.SHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	downloader := newDownloader(dir, []Artifact{broken, good}, quietLogger())
	downloader.Start(context.Background())

	deadline := time.Now().Add(3 * time.Second)
	for {
		snapshot := downloader.Snapshot()
		if snapshot.Status == StatusError {
			if snapshot.Done != 1 {
				t.Fatalf("the good file must still be done, snapshot %+v", snapshot)
			}
			var brokenState FileState
			for _, file := range snapshot.Files {
				if file.File == "broken.onnx" {
					brokenState = file
				}
			}
			if brokenState.Status != FileError || brokenState.Error == "" {
				t.Fatalf("broken file must carry an error: %+v", brokenState)
			}
			if snapshot.Error == "" {
				t.Fatalf("aggregate error must be set: %+v", snapshot)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("download never reached error state: %+v", downloader.Snapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDownloaderDisableReportsDisabled(t *testing.T) {
	payload := []byte("nope")
	artifact := artifactFor("model.onnx", payload)
	downloader := newDownloader(t.TempDir(), []Artifact{artifact}, quietLogger())
	downloader.Disable()
	if snapshot := downloader.Snapshot(); snapshot.Status != StatusDisabled {
		t.Fatalf("status = %q, want disabled", snapshot.Status)
	}
	downloader.Start(context.Background())
	if snapshot := downloader.Snapshot(); snapshot.Status != StatusDisabled {
		t.Fatalf("Start must not override disabled, got %q", snapshot.Status)
	}
}

func writeFile(dir, name string, payload []byte) error {
	return os.WriteFile(filepath.Join(dir, name), payload, 0o644)
}
