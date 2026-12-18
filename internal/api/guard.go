package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/LinuxSuRen/face-recognition-server/internal/guard"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// guardAPI exposes the local screen guard: configuration, live status, the
// test-lock button, the newest camera frame and the audit trail.
//
// Every route is admin-only (see isAdminOnlyPath): the guard locks the
// machine the server runs on, so it must not be drivable by ordinary users.
type guardAPI struct {
	manager *guard.Manager
	store   *store.Store
	logger  *slog.Logger
}

func registerGuardRoutes(mux *http.ServeMux, deps Deps) {
	api := &guardAPI{manager: deps.Guard, store: deps.Store, logger: deps.Logger}
	mux.HandleFunc("GET /api/v1/guard/status", api.status)
	mux.HandleFunc("GET /api/v1/guard/sources", api.sources)
	mux.HandleFunc("PUT /api/v1/guard/configuration", api.updateConfiguration)
	mux.HandleFunc("POST /api/v1/guard/lock", api.lock)
	mux.HandleFunc("GET /api/v1/guard/frame", api.frame)
	mux.HandleFunc("GET /api/v1/guard/events", api.listEvents)
	mux.HandleFunc("GET /api/v1/guard/events/{id}/image", api.eventImage)
}

// status returns the live guard state plus the effective configuration.
func (api *guardAPI) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, api.manager.Status())
}

// sources lists the video sources the admin can pick, plus the configured one
// so a still-picture self-test never vanishes from the dropdown.
func (api *guardAPI) sources(w http.ResponseWriter, _ *http.Request) {
	current := api.manager.Settings().Source
	writeJSON(w, http.StatusOK, map[string]any{
		"data":    guard.AvailableSources(current),
		"current": current,
	})
}

// guardConfigurationPayload patches the guard settings; omitted fields keep
// their current value.
type guardConfigurationPayload struct {
	Enabled          *bool   `json:"enabled"`
	Source           *string `json:"source"`
	LockAfterSeconds *int    `json:"lock_after_seconds"`
	CooldownSeconds  *int    `json:"cooldown_seconds"`
	Trigger          *string `json:"trigger"`
}

// updateConfiguration validates, applies and persists the guard settings.
func (api *guardAPI) updateConfiguration(w http.ResponseWriter, r *http.Request) {
	var body guardConfigurationPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return
	}
	settings := api.manager.Settings()
	if body.Enabled != nil {
		settings.Enabled = *body.Enabled
	}
	if body.Source != nil {
		settings.Source = *body.Source
	}
	if body.LockAfterSeconds != nil {
		settings.LockAfterSeconds = *body.LockAfterSeconds
	}
	if body.CooldownSeconds != nil {
		settings.CooldownSeconds = *body.CooldownSeconds
	}
	if body.Trigger != nil {
		settings.Trigger = *body.Trigger
	}
	// validate explicitly provided values before normalization: silently
	// replacing an out-of-range value with a default would hide admin typos
	if body.Source != nil && strings.TrimSpace(*body.Source) == "" {
		writeError(w, http.StatusUnprocessableEntity, "视频源不能为空（示例：/dev/video0 或 image:/path/photo.jpg）")
		return
	}
	if body.LockAfterSeconds != nil && (*body.LockAfterSeconds < 1 || *body.LockAfterSeconds > 60) {
		writeError(w, http.StatusUnprocessableEntity, "触发延迟需在 1-60 秒之间")
		return
	}
	if body.CooldownSeconds != nil && (*body.CooldownSeconds < 5 || *body.CooldownSeconds > 3600) {
		writeError(w, http.StatusUnprocessableEntity, "冷却时间需在 5-3600 秒之间")
		return
	}
	if body.Trigger != nil && !guard.ValidTrigger(*body.Trigger) {
		writeError(w, http.StatusUnprocessableEntity,
			"触发条件只支持 unknown_face（陌生人）、no_known_face（已录入的人离开）或 no_face（画面无人）")
		return
	}
	settings = settings.Normalized()
	if err := settings.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := api.manager.Check(settings); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err := api.manager.Configure(settings); err != nil {
		writeError(w, http.StatusConflict, "启停屏幕守护失败："+err.Error())
		return
	}
	if err := guard.SaveSettings(r.Context(), api.store, settings); err != nil {
		api.logger.Error("[guard] saving settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "保存屏幕守护设置失败")
		return
	}
	api.logger.Info("[guard] settings updated",
		"enabled", settings.Enabled, "source", settings.Source,
		"lock_after_seconds", settings.LockAfterSeconds,
		"cooldown_seconds", settings.CooldownSeconds, "trigger", settings.Trigger)
	writeJSON(w, http.StatusOK, api.manager.Status())
}

// lock locks the screen right now; it is the "test lock" button and still
// works with the guard disabled, which is how the mechanism gets verified on
// a machine without a camera.
func (api *guardAPI) lock(w http.ResponseWriter, r *http.Request) {
	if err := api.manager.ManualLock(r.Context()); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"locked": true})
}

// frame serves the newest camera frame for the aim/debug preview.
func (api *guardAPI) frame(w http.ResponseWriter, _ *http.Request) {
	frame, ok := api.manager.LatestFrame()
	if !ok {
		writeError(w, http.StatusNotFound, "暂无摄像头画面")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(frame); err != nil {
		api.logger.Warn("[guard] writing frame failed", "error", err)
	}
}

// listEvents pages the audit trail (newest first).
func (api *guardAPI) listEvents(w http.ResponseWriter, r *http.Request) {
	query := parsePageQuery(r)
	events, total, err := api.store.ListGuardEvents(r.Context(), query.Page, query.PageSize)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "加载屏幕守护记录失败")
		return
	}
	if events == nil {
		events = []store.GuardEvent{}
	}
	for i := range events {
		if events[i].HasImage {
			events[i].ImageMimeType = "/api/v1/guard/events/" +
				strconv.FormatInt(events[i].ID, 10) + "/image"
		} else {
			events[i].ImageMimeType = ""
		}
	}
	writeJSON(w, http.StatusOK, PageResponse{
		Data: events, Page: query.Page, Total: total, PageSize: query.PageSize,
	})
}

// eventImage serves the frame snapshot of one event.
func (api *guardAPI) eventImage(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r, "id")
	if !ok {
		return
	}
	image, mimeType, err := api.store.GetGuardEventImage(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "记录照片不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "读取记录照片失败")
		return
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(image)
}
