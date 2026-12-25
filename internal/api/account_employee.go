package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/LinuxSuRen/face-recognition-server/internal/auth"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

func (api *authAPI) bindingAdmin(w http.ResponseWriter, r *http.Request) *store.User {
	user := api.deps.SessionUser(r)
	if !api.deps.AuthEnabled || user == nil || user.Role != auth.AdminRole {
		writeError(w, 403, "仅管理员可以关联员工")
		return nil
	}
	return user
}

func (api *authAPI) eligibleEmployees(w http.ResponseWriter, r *http.Request) {
	if api.bindingAdmin(w, r) == nil {
		return
	}
	employees, err := api.deps.Store.EligibleEmployees(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		writeError(w, 500, "加载可关联员工失败")
		return
	}
	writeJSON(w, 200, map[string]any{"data": employees})
}

func (api *authAPI) bindEmployee(w http.ResponseWriter, r *http.Request) {
	actor := api.bindingAdmin(w, r)
	if actor == nil {
		return
	}
	if http.NewCrossOriginProtection().Check(r) != nil {
		writeError(w, 403, "请在当前系统中操作")
		return
	}
	id, ok := parseID(w, r, "id")
	if !ok {
		return
	}
	// Only an explicit null unlinks; an omitted or mistyped field never does.
	var body struct {
		EmployeeID json.RawMessage `json:"employee_id"`
	}
	var employeeID *int64
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || json.Unmarshal(body.EmployeeID, &employeeID) != nil || (employeeID != nil && *employeeID <= 0) {
		writeError(w, 400, "请选择有效的员工，解除关联请明确提交空值")
		return
	}
	err := api.deps.Store.SetBoundEmployee(r.Context(), id, employeeID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, 404, "账号不存在")
	case errors.Is(err, store.ErrBindingConflict):
		writeError(w, 409, "员工已被关联、已停用或没有可用的人脸样本，请刷新后重选")
	case err != nil:
		writeError(w, 500, "保存关联失败，原关联未改变")
	default:
		if api.deps.Logger != nil {
			api.deps.Logger.Info("[auth] employee binding changed", "actor_id", actor.ID, "user_id", id, "employee_id", string(body.EmployeeID))
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
