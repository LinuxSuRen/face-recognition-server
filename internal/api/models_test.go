package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/models"
)

func TestModelsStatusEndpointReportsDownloaderState(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	downloader := models.NewDownloader(t.TempDir(), logger)
	handler := NewRouter(Deps{
		Logger:      logger,
		AuthEnabled: false,
		Models:      downloader,
	})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/models/status", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var snapshot models.Snapshot
	if err := json.Unmarshal(recorder.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("decoding snapshot: %v", err)
	}
	if snapshot.Total == 0 {
		t.Fatalf("the standard artifacts must be listed, got %+v", snapshot)
	}
	for _, file := range snapshot.Files {
		if file.Path == "" || file.URL == "" {
			t.Fatalf("every file must carry its path and url: %+v", file)
		}
	}
}

func TestModelsStatusEndpointAbsentWhenNoDownloader(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := NewRouter(Deps{Logger: logger, AuthEnabled: false})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/models/status", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	// no downloader registered: the route is not mounted, so the SPA handler
	// answers with the embedded index.html instead of a JSON snapshot
	contentType := recorder.Header().Get("Content-Type")
	if contentType == "application/json" || contentType == "application/json; charset=utf-8" {
		t.Fatalf("unexpected JSON response without a downloader: %s", recorder.Body.String())
	}
}
