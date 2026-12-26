package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/LinuxSuRen/face-recognition-server/internal/auth"
	"github.com/LinuxSuRen/face-recognition-server/internal/fleet"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

type deviceHub interface {
	Issue(context.Context, int64) (string, error)
	Status(int64) fleet.Status
	Apply(int64)
	Control(context.Context, int64, string) error
}

type deviceAPI struct {
	db     *store.Store
	fleet  *fleet.Manager
	hub    deviceHub // test injection; nil in production
	logger *slog.Logger
}

// liveHub resolves the running listener, or nil when the fleet feature is
// disabled. The listener can be started or stopped from the admin UI, so it is
// resolved per request rather than captured once at router construction.
func (api deviceAPI) liveHub() deviceHub {
	if api.fleet != nil {
		// Hub returns a concrete *fleet.Hub; do not wrap a nil pointer into
		// the interface or the == nil check in handle would never fire.
		if h := api.fleet.Hub(); h != nil {
			return h
		}
		return nil
	}
	return api.hub
}

type deviceRow struct {
	store.Device
	Status fleet.Status `json:"status"`
	Mine   bool         `json:"mine"`
}

type deviceList struct {
	PageResponse
	Enabled bool `json:"enabled"`
}

const devicePageSize = 20

func (api deviceAPI) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/devices", api.handle("list"))
	mux.HandleFunc("POST /api/v1/devices/tokens", api.handle("issue"))
	mux.HandleFunc("GET /api/v1/devices/{id}/events", api.handle("events"))
	mux.HandleFunc("PUT /api/v1/devices/{id}/policy", api.handle("policy"))
	mux.HandleFunc("DELETE /api/v1/devices/{id}", api.handle("revoke"))
	mux.HandleFunc("POST /api/v1/devices/{id}/lock", api.handle("lock"))
	mux.HandleFunc("POST /api/v1/devices/{id}/wake", api.handle("wake"))
}

// The operation is fixed by the route, never by a request parameter.
func (api deviceAPI) handle(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user, _ := r.Context().Value(sessionUserKey{}).(*store.User)
		if user != nil && (!user.Enabled || user.ID <= 0) {
			deviceError(w, 401, "DEVICE-1001", "请使用有效账号登录后再试")
			return
		}
		if user == nil || api.liveHub() == nil {
			if op == "list" {
				writeJSON(w, 200, deviceList{PageResponse: PageResponse{Data: []deviceRow{}, Page: 1, PageSize: devicePageSize}})
			} else {
				deviceError(w, 503, "DEVICE-1002", "设备管理未启用，请联系管理员")
			}
			return
		}
		if http.NewCrossOriginProtection().Check(r) != nil {
			deviceError(w, 403, "DEVICE-1003", "请在当前系统中操作")
			return
		}
		if op != "list" && op != "events" {
			if r.URL.RawQuery != "" || (op != "policy" && !emptyDeviceRequest(w, r)) {
				deviceError(w, 400, "DEVICE-1004", "请求不正确，请刷新后重试")
				return
			}
		}
		if err := api.run(w, r, user, op); err != nil {
			api.failure(w, op, err)
		}
	}
}

// Bodyless operations also accept an empty JSON object from web clients.
func emptyDeviceRequest(w http.ResponseWriter, r *http.Request) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	var empty *struct{}
	err := dec.Decode(&empty)
	return err == io.EOF || (err == nil && empty != nil && dec.Decode(new(any)) == io.EOF)
}

func (api deviceAPI) run(w http.ResponseWriter, r *http.Request, user *store.User, op string) error {
	ctx := r.Context()
	hub := api.liveHub()
	switch op {
	case "list":
		owner := user.ID
		if user.Role == auth.AdminRole {
			owner = 0
		}
		devices, err := api.db.ListDevices(ctx, owner)
		if err != nil {
			return err
		}
		page, items := devicePage(r, devices)
		rows := make([]deviceRow, 0, len(items))
		for _, d := range items {
			st := hub.Status(d.ID)
			if d.OwnerID != user.ID {
				st.Locked = nil
			}
			rows = append(rows, deviceRow{Device: d, Status: st, Mine: d.OwnerID == user.ID})
		}
		page.Data = rows
		writeJSON(w, 200, deviceList{PageResponse: page, Enabled: true})
		return nil
	case "issue":
		if r.TLS == nil && !directLocal(r) {
			deviceError(w, 403, "DEVICE-1009", "请使用安全连接或在服务器本机生成注册令牌")
			return nil
		}
		token, err := hub.Issue(ctx, user.ID)
		if err != nil {
			return err
		}
		writeJSON(w, 200, map[string]any{"token": token, "expires_in": 600})
		return nil
	}

	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return store.ErrDeviceNotFound
	}
	d, err := api.db.GetDevice(ctx, id)
	if err != nil {
		return err
	}
	// Do not reveal whether an inaccessible device exists. Admin management
	// rights never include viewing another user's events or manual control.
	adminChange := user.Role == auth.AdminRole && (op == "policy" || op == "revoke")
	if (d.OwnerID != user.ID && !adminChange) || (d.Revoked && op != "events") {
		return store.ErrDeviceNotFound
	}
	switch op {
	case "events":
		events, err := api.db.DeviceEvents(ctx, id)
		if err != nil {
			return err
		}
		page, items := devicePage(r, events)
		page.Data = items
		writeJSON(w, 200, page)
		return nil
	case "policy":
		policy, ok := readDevicePolicy(w, r)
		if !ok {
			return store.ErrDevicePolicy
		}
		if err := api.db.SaveDevicePolicy(ctx, id, policy); err != nil {
			return err
		}
		hub.Apply(id)
	case "revoke":
		if err := api.db.RevokeDevice(ctx, id); err != nil {
			return err
		}
		hub.Apply(id)
	case "lock", "wake":
		if err := hub.Control(ctx, id, op); err != nil {
			return err
		}
	default:
		return store.ErrDeviceNotFound
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
	return nil
}

// Require an explicit full replacement, including false, empty string and []
// values. The store validates ranges and trusted accounts atomically.
func readDevicePolicy(w http.ResponseWriter, r *http.Request) (store.DevicePolicy, bool) {
	var p store.DevicePolicy
	var body struct {
		*store.DevicePolicy
		Enabled       *bool   `json:"enabled"`
		CameraID      *string `json:"camera_id"`
		WakeOnTrusted *bool   `json:"wake_on_trusted"`
	}
	body.DevicePolicy = &p
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF ||
		body.Enabled == nil || body.CameraID == nil || body.WakeOnTrusted == nil || p.TrustedUserIDs == nil ||
		strings.Contains(*body.CameraID, "://") {
		return p, false
	}
	p.Enabled, p.CameraID, p.WakeOnTrusted = *body.Enabled, *body.CameraID, *body.WakeOnTrusted
	return p, true
}

func devicePage[T any](r *http.Request, all []T) (PageResponse, []T) {
	q := parsePageQueryDefault(r, devicePageSize)
	page := PageResponse{Page: q.Page, PageSize: q.PageSize, Total: len(all)}
	// Bound the page before multiplication to avoid overflowing Offset.
	if len(all) == 0 || q.Page-1 > (len(all)-1)/q.PageSize {
		return page, []T{}
	}
	start := q.Offset()
	return page, all[start:min(start+q.PageSize, len(all))]
}

func deviceError(w http.ResponseWriter, status int, code, detail string) {
	writeJSON(w, status, map[string]string{"code": code, "detail": detail})
}

func (api deviceAPI) failure(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, store.ErrDeviceNotFound):
		deviceError(w, 404, "DEVICE-1005", "设备不存在或不可访问，请刷新设备列表")
	case errors.Is(err, store.ErrDevicePolicy):
		deviceError(w, 400, "DEVICE-1006", "请检查守护设置和信任账号后重试")
	default:
		if api.logger != nil {
			api.logger.Error("[devices] operation failed", "operation", op, "error", err)
		}
		if op == "lock" || op == "wake" {
			deviceError(w, 503, "DEVICE-1007", "操作未确认，请检查设备连接和授权后再试")
		} else {
			deviceError(w, 500, "DEVICE-1008", "设备服务暂不可用，请稍后重试")
		}
	}
}
