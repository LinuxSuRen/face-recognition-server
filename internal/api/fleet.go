package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sync"

	"github.com/LinuxSuRen/face-recognition-server/internal/fleet"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// fleetAPI exposes the optional device listener configuration so an admin can
// enable, disable or retarget the fleet feature from the UI without editing
// environment variables or restarting the process. Admin-only (see
// isAdminOnlyPath): it controls who may enroll desktops.
type fleetAPI struct {
	configureMu sync.Mutex // serialize read-modify-write on the fleet listener
	manager     *fleet.Manager
	store       *store.Store
	logger      *slog.Logger
}

func registerFleetRoutes(mux *http.ServeMux, deps Deps) {
	api := &fleetAPI{manager: deps.Fleet, store: deps.Store, logger: deps.Logger}
	mux.HandleFunc("GET /api/v1/fleet/configuration", api.getConfiguration)
	mux.HandleFunc("PUT /api/v1/fleet/configuration", api.updateConfiguration)
}

type fleetConfigResponse struct {
	Enabled   bool   `json:"enabled"`
	Addr      string `json:"addr"`
	Hosts     string `json:"hosts"`
	Running   bool   `json:"running"`
	Listening string `json:"listening"`
}

func (api *fleetAPI) getConfiguration(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if api.manager == nil {
		writeJSON(w, http.StatusOK, fleetConfigResponse{})
		return
	}
	cfg := api.manager.Config()
	writeJSON(w, http.StatusOK, fleetConfigResponse{
		Enabled:   cfg.Enabled,
		Addr:      cfg.Addr,
		Hosts:     cfg.Hosts,
		Running:   api.manager.Hub() != nil,
		Listening: api.manager.ListeningAddr(),
	})
}

// fleetConfigurationPayload patches the fleet listener settings; omitted
// fields keep their current value.
type fleetConfigurationPayload struct {
	Enabled *bool   `json:"enabled"`
	Addr    *string `json:"addr"`
	Hosts   *string `json:"hosts"`
}

func (api *fleetAPI) updateConfiguration(w http.ResponseWriter, r *http.Request) {
	if api.manager == nil || api.store == nil {
		writeError(w, http.StatusServiceUnavailable, "设备服务未初始化，请稍后重试")
		return
	}
	var body fleetConfigurationPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return
	}
	api.configureMu.Lock()
	defer api.configureMu.Unlock()

	cfg := api.manager.Config()
	if body.Enabled != nil {
		cfg.Enabled = *body.Enabled
	}
	if body.Addr != nil {
		cfg.Addr = *body.Addr
	}
	if body.Hosts != nil {
		cfg.Hosts = *body.Hosts
	}
	if err := api.manager.Check(cfg); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := api.manager.Configure(cfg); err != nil {
		writeError(w, http.StatusConflict, "启停设备服务失败："+err.Error())
		return
	}
	if err := fleet.SaveSettings(r.Context(), api.store, cfg); err != nil {
		api.logger.Error("[fleet] saving settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "保存设备服务设置失败")
		return
	}
	api.logger.Info("[fleet] configuration updated", "enabled", cfg.Enabled, "addr", cfg.Addr)
	writeJSON(w, http.StatusOK, fleetConfigResponse{
		Enabled:   cfg.Enabled,
		Addr:      cfg.Addr,
		Hosts:     cfg.Hosts,
		Running:   api.manager.Hub() != nil,
		Listening: api.manager.ListeningAddr(),
	})
}
