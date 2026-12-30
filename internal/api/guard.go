package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/LinuxSuRen/face-recognition-server/internal/guard"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// guardAPI exposes the screen guard: configuration, live status, the
// test-lock button, the newest camera frame and the audit trail.
//
// Every route is admin-only (see isAdminOnlyPath): the guard locks the
// selected desktop, so it must not be drivable by ordinary users.
type guardAPI struct {
	configureMu sync.Mutex // serialize guard and camera read/modify/persist operations
	manager     *guard.Manager
	store       *store.Store
	logger      *slog.Logger
}

func registerGuardRoutes(mux *http.ServeMux, deps Deps) {
	api := &guardAPI{manager: deps.Guard, store: deps.Store, logger: deps.Logger}
	mux.HandleFunc("GET /api/v1/camera/settings", api.cameraSettings)
	mux.HandleFunc("PUT /api/v1/camera/settings", api.applyCamera)
	mux.HandleFunc("GET /api/v1/camera/frame", api.cameraFrame)
	mux.HandleFunc("GET /api/v1/guard/status", api.status)
	mux.HandleFunc("GET /api/v1/guard/sources", api.sources)
	mux.HandleFunc("PUT /api/v1/guard/configuration", api.updateConfiguration)
	mux.HandleFunc("POST /api/v1/guard/lock", api.lock)
	mux.HandleFunc("GET /api/v1/guard/locked", api.locked)
	mux.HandleFunc("POST /api/v1/guard/wake", api.wake)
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
func (api *guardAPI) sources(w http.ResponseWriter, r *http.Request) {
	current := api.manager.Settings().Source
	options, agents := api.manager.DiscoverSources(r.Context(), current)
	writeJSON(w, http.StatusOK, map[string]any{
		"data":    options,
		"agents":  agents,
		"current": current,
	})
}

// guardConfigurationPayload patches the guard settings; omitted fields keep
// their current value.
type guardConfigurationPayload struct {
	Enabled             *bool    `json:"enabled"`
	Source              *string  `json:"source"`
	LockAfterSeconds    *int     `json:"lock_after_seconds"`
	CooldownSeconds     *int     `json:"cooldown_seconds"`
	Trigger             *string  `json:"trigger"`
	TrustMode           *string  `json:"trust_mode"`
	TrustedEmployees    *[]int64 `json:"trusted_employee_ids"`
	WakeOnTrusted       *bool    `json:"wake_on_trusted"`
	AutoUnlockOnTrusted *bool    `json:"auto_unlock_on_trusted"`
	RequireEyesOpen     *bool    `json:"require_eyes_open"`
	EyesIdleSeconds     *int     `json:"eyes_idle_seconds"`
	EyesConfirmSeconds  *int     `json:"eyes_confirm_seconds"`
	WakeDelaySeconds    *int     `json:"wake_delay_seconds"`
	WakeCooldown        *int     `json:"wake_cooldown_seconds"`
	PresentMultiplier   *float64 `json:"present_multiplier"`
	TrustedGraceSeconds *int     `json:"trusted_grace_seconds"`
	PersonDetection     *bool    `json:"person_detection"`
	PersonReid          *bool    `json:"person_reid"`
	ReidThreshold       *float64 `json:"reid_threshold"`
}

// updateConfiguration validates, applies and persists the guard settings.
func (api *guardAPI) updateConfiguration(w http.ResponseWriter, r *http.Request) {
	var body guardConfigurationPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return
	}
	api.configureMu.Lock()
	defer api.configureMu.Unlock()
	settings := api.manager.Settings()
	// Validate explicitly provided values before normalization turns 0/1 into
	// defaults; otherwise an out-of-range request would be silently accepted.
	if body.LockAfterSeconds != nil && (*body.LockAfterSeconds < 1 || *body.LockAfterSeconds > 60) {
		writeError(w, http.StatusUnprocessableEntity, "触发延迟需在 1-60 秒之间")
		return
	}
	if body.CooldownSeconds != nil && (*body.CooldownSeconds < 5 || *body.CooldownSeconds > 3600) {
		writeError(w, http.StatusUnprocessableEntity, "冷却时间需在 5-3600 秒之间")
		return
	}
	if body.Source != nil && strings.TrimSpace(*body.Source) == "" {
		writeError(w, http.StatusUnprocessableEntity, "摄像头来源不能为空")
		return
	}
	if body.Trigger != nil && !guard.ValidTrigger(*body.Trigger) {
		writeError(w, http.StatusUnprocessableEntity, "触发条件只支持 unknown_face、no_known_face 或 no_face")
		return
	}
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
	if body.TrustMode != nil {
		settings.TrustMode = *body.TrustMode
	}
	if body.TrustedEmployees != nil {
		settings.TrustedEmployeeIDs = *body.TrustedEmployees
	}
	if body.WakeOnTrusted != nil {
		settings.WakeOnTrusted = *body.WakeOnTrusted
	}
	if body.AutoUnlockOnTrusted != nil {
		settings.AutoUnlockOnTrusted = *body.AutoUnlockOnTrusted
	}
	if body.RequireEyesOpen != nil {
		settings.RequireEyesOpen = *body.RequireEyesOpen
	}
	if body.EyesIdleSeconds != nil {
		settings.EyesIdleSeconds = *body.EyesIdleSeconds
	}
	if body.EyesConfirmSeconds != nil {
		settings.EyesConfirmSeconds = *body.EyesConfirmSeconds
	}
	if body.WakeDelaySeconds != nil {
		settings.WakeDelaySeconds = *body.WakeDelaySeconds
	}
	if body.WakeCooldown != nil {
		settings.WakeCooldownSeconds = *body.WakeCooldown
	}
	if body.PresentMultiplier != nil {
		settings.PresentMultiplier = *body.PresentMultiplier
	}
	if body.TrustedGraceSeconds != nil {
		settings.TrustedGraceSeconds = *body.TrustedGraceSeconds
	}
	if body.PersonDetection != nil {
		settings.PersonDetection = *body.PersonDetection
	}
	if body.PersonReid != nil {
		settings.PersonReid = *body.PersonReid
	}
	if body.ReidThreshold != nil {
		if *body.ReidThreshold <= 0 || *body.ReidThreshold > 1 {
			writeError(w, http.StatusUnprocessableEntity, "外貌相似度阈值必须大于 0 且不超过 1")
			return
		}
		settings.ReidThreshold = *body.ReidThreshold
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
			"触发条件只支持 unknown_face（出现未授信的人）、no_known_face（画面中没有授信的人）或 no_face（画面无人）")
		return
	}
	if body.WakeDelaySeconds != nil && (*body.WakeDelaySeconds < 1 || *body.WakeDelaySeconds > 10) {
		writeError(w, http.StatusUnprocessableEntity, "唤醒延迟需在 1-10 秒之间")
		return
	}
	if body.WakeCooldown != nil && (*body.WakeCooldown < 5 || *body.WakeCooldown > 300) {
		writeError(w, http.StatusUnprocessableEntity, "唤醒冷却需在 5-300 秒之间")
		return
	}
	if body.TrustMode != nil && !guard.ValidTrustMode(*body.TrustMode) {
		writeError(w, http.StatusUnprocessableEntity,
			"信任策略只支持 all（全部已录入人员）或 allowlist（仅指定员工名单）")
		return
	}
	if body.TrustedEmployees != nil && body.TrustMode == nil &&
		api.manager.Settings().TrustMode == guard.TrustModeAllowlist {
		// the caller updates just the list; validate it against the enabled mode
		settings.TrustMode = guard.TrustModeAllowlist
	}
	if settings.TrustMode == guard.TrustModeAllowlist {
		if len(settings.TrustedEmployeeIDs) == 0 {
			writeError(w, http.StatusUnprocessableEntity, "信任名单为空：请至少选择一名授信员工")
			return
		}
		for _, id := range settings.TrustedEmployeeIDs {
			employee, err := api.store.GetEmployee(r.Context(), id)
			if err != nil {
				writeError(w, http.StatusUnprocessableEntity,
					fmt.Sprintf("信任名单中的员工不存在（id=%d）", id))
				return
			}
			if !employee.Enabled {
				writeError(w, http.StatusUnprocessableEntity,
					fmt.Sprintf("信任名单中的员工已停用（%s）", employee.Name))
				return
			}
		}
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
		"cooldown_seconds", settings.CooldownSeconds, "trigger", settings.Trigger,
		"trust_mode", settings.TrustMode,
		"trusted_employees", len(settings.TrustedEmployeeIDs),
		"wake_on_trusted", settings.WakeOnTrusted,
		"auto_unlock_on_trusted", settings.AutoUnlockOnTrusted,
		"wake_delay_seconds", settings.WakeDelaySeconds,
		"wake_cooldown_seconds", settings.WakeCooldownSeconds,
		"require_eyes_open", settings.RequireEyesOpen,
		"eyes_idle_seconds", settings.EyesIdleSeconds,
		"eyes_confirm_seconds", settings.EyesConfirmSeconds,
		"present_multiplier", settings.PresentMultiplier,
		"trusted_grace_seconds", settings.TrustedGraceSeconds,
		"person_detection", settings.PersonDetection,
		"person_reid", settings.PersonReid,
		"reid_threshold", settings.ReidThreshold)
	writeJSON(w, http.StatusOK, api.manager.Status())
}

func (api *guardAPI) locked(w http.ResponseWriter, r *http.Request) {
	locked, known := api.manager.Locked(r.Context())
	writeJSON(w, http.StatusOK, map[string]bool{"locked": locked, "known": known})
}

// wake wakes the display right now; it is the "test wake" button and still
// works with the guard disabled, which is how the mechanism gets verified
// without locking the screen first.
func (api *guardAPI) wake(w http.ResponseWriter, r *http.Request) {
	if err := api.manager.WakeDisplay(r.Context()); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"woke": true})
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
func (api *guardAPI) frame(w http.ResponseWriter, req *http.Request) {
	var frame []byte
	var ok bool
	if query := req.URL.Query(); query.Has("analysis_id") {
		frame, ok = api.manager.AnalyzedFrame(query.Get("analysis_id"))
	} else {
		frame, ok = api.manager.LatestFrame()
	}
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
