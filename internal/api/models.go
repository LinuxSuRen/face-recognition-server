package api

import (
	"net/http"

	"github.com/LinuxSuRen/face-recognition-server/internal/models"
)

// modelsAPI exposes the background model download progress to the UI. It is a
// read-only view: the downloader itself is owned by main.
type modelsAPI struct {
	downloader *models.Downloader
}

func registerModelsRoutes(mux *http.ServeMux, downloader *models.Downloader) {
	if downloader == nil {
		return
	}
	api := &modelsAPI{downloader: downloader}
	mux.HandleFunc("GET /api/v1/models/status", api.status)
}

// status returns the downloader snapshot: per-file progress, errors and paths.
func (api *modelsAPI) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, api.downloader.Snapshot())
}
