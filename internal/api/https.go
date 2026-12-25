package api

import (
	"encoding/json"
	"html/template"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/LinuxSuRen/face-recognition-server/internal/auth"
	"github.com/LinuxSuRen/face-recognition-server/internal/secureweb"
	"rsc.io/qr"
)

const rootPath = "/api/v1/auth/https/ca.crt"

func requestHostname(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	return strings.ToLower(host)
}

// A reverse proxy on the server is not the browser. Never infer locality
// from a client-supplied forwarding address or a loopback peer alone.
func directLocal(r *http.Request) bool {
	host := requestHostname(r)
	return net.ParseIP(directClientIP(r)).IsLoopback() &&
		(host == "localhost" || net.ParseIP(host).IsLoopback()) &&
		r.Header.Get("Forwarded") == "" && r.Header.Get("X-Forwarded-For") == "" &&
		r.Header.Get("X-Real-IP") == "" && r.Header.Get("X-Forwarded-Host") == "" && r.Header.Get("X-Forwarded-Proto") == ""
}

func registerHTTPS(mux *http.ServeMux, deps Deps) {
	manager := deps.HTTPS
	mux.HandleFunc("GET /api/v1/auth/https", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var s secureweb.Status
		if manager != nil {
			s = manager.Status()
		}
		// Expose only whether the current hostname is covered, not other LAN addresses.
		hosts := []string{}
		if host := requestHostname(r); s.Active && slices.Contains(s.Hosts, host) {
			hosts = append(hosts, host)
		}
		writeJSON(w, 200, map[string]any{"active": s.Active, "port": s.Port, "local_ca": s.Active && s.Mode == "local", "ca_fingerprint": s.CAFingerprint, "hosts": hosts})
	})
	mux.HandleFunc("GET "+rootPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if manager == nil {
			http.NotFound(w, r)
			return
		}
		der := manager.RootDER()
		if len(der) == 0 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-x509-ca-cert")
		w.Header().Set("Content-Disposition", `attachment; filename="face-server-ca.crt"`)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(der)
	})
	// Require a real administrator even in installations that disable ordinary
	// session checks. Do not accept cross-origin browser configuration changes.
	protection := http.NewCrossOriginProtection()
	admin := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !deps.AuthEnabled {
			writeError(w, 403, "请先启用管理员登录认证")
			return
		}
		if user := deps.SessionUser(r); user == nil || user.Role != auth.AdminRole {
			writeError(w, 403, "需要管理员权限")
			return
		}
		if manager == nil {
			writeError(w, 503, "HTTPS 管理未初始化")
			return
		}
		canUpload := r.TLS != nil || directLocal(r)
		var s secureweb.Status
		if r.Method == http.MethodPut {
			if protection.Check(r) != nil {
				writeError(w, 403, "请在系统管理页面更新 HTTPS 设置")
				return
			}
			var config secureweb.Config
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 384<<10))
			dec.DisallowUnknownFields()
			if dec.Decode(&config) != nil || dec.Decode(new(any)) != io.EOF || len(config.CertPEM) > 128<<10 || len(config.KeyPEM) > 128<<10 {
				writeError(w, 400, "设置格式无效或证书文件过大")
				return
			}
			if !canUpload && (config.KeyPEM != "" || config.CertPEM != "") {
				writeError(w, 403, "请使用 HTTPS 或在服务器本机上传证书")
				return
			}
			var err error
			s, err = manager.Apply(config)
			if err != nil {
				writeError(w, 422, err.Error())
				return
			}
			if deps.Logger != nil {
				deps.Logger.Info("[server] HTTPS settings changed", "port", s.Port, "active", s.Active, "keep_http", s.KeepHTTP)
			}
		} else {
			s = manager.Status()
		}
		if r.URL.Path == "/api/v1/https/qr" {
			value := r.URL.Query().Get("url")
			if !s.Active || !slices.Contains(s.URLs, value) {
				writeError(w, 422, "请选择当前 HTTPS 访问地址")
				return
			}
			code, err := qr.Encode(value, qr.M)
			if err != nil {
				writeError(w, 422, "无法生成二维码")
				return
			}
			code.Scale = 6
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(code.PNG())
			return
		}
		s.CanUpload = canUpload
		writeJSON(w, 200, s)
	}
	mux.HandleFunc("GET /api/v1/https/settings", admin)
	mux.HandleFunc("PUT /api/v1/https/settings", admin)
	mux.HandleFunc("GET /api/v1/https/qr", admin)
}

var upgradePage = template.Must(template.New("https").Parse(`<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>请使用 HTTPS</title><main style="max-width:32rem;margin:8vh auto;padding:1rem;font:16px/1.7 system-ui;overflow-wrap:anywhere"><h2>请使用 HTTPS 安全访问</h2><p>管理员已停止通过 HTTP 提供登录和业务服务。</p>{{if .URL}}<a href="{{.URL}}">打开 {{.URL}}</a>{{else}}请向管理员获取证书包含的访问地址。{{end}}{{if .Fingerprint}}<p>请先通过可信渠道向管理员核对 SHA-256 指纹，确认一致后再安装并信任根证书。不要仅凭此页面安装。</p><code>{{.Fingerprint}}</code><p><a href="/api/v1/auth/https/ca.crt">下载公开根证书</a></p>{{end}}</main></html>`))

// Keep the original socket for recovery and trust bootstrap. Never redirect
// POST bodies or build links from an unchecked Host header.
func httpsGate(manager *secureweb.Manager, next http.Handler) http.Handler {
	if manager == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil && r.URL.Path != rootPath && r.URL.Path != "/api/v1/auth/https" {
			s := manager.Status()
			// A bind or renewal failure must not silently re-enable remote
			// plaintext access. Allow loopback recovery when HTTPS is down.
			if s.Enabled && !s.KeepHTTP && (s.Active || !directLocal(r)) {
				w.Header().Set("Cache-Control", "no-store")
				if r.Method != http.MethodGet || strings.HasPrefix(r.URL.Path, "/api/") {
					writeError(w, 403, "请使用 HTTPS 安全访问")
					return
				}
				link := ""
				if host := requestHostname(r); s.Active && slices.Contains(s.Hosts, host) {
					link = "https://" + net.JoinHostPort(host, strconv.Itoa(s.Port)) + "/login"
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				_ = upgradePage.Execute(w, struct{ URL, Fingerprint string }{link, s.CAFingerprint})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
