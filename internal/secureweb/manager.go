// Package secureweb manages the optional HTTPS listener alongside the HTTP server.
package secureweb

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Config is write-only: uploaded material must never be echoed to the caller.
type Config struct {
	Enabled  bool     `json:"enabled"`
	Port     int      `json:"port"`
	KeepHTTP bool     `json:"keep_http"`
	Mode     string   `json:"mode"`
	Hosts    []string `json:"hosts"`
	Reissue  bool     `json:"reissue,omitempty"`
	CertPEM  string   `json:"cert_pem,omitempty"`
	KeyPEM   string   `json:"key_pem,omitempty"`
}

// Status contains only public information. The API determines CanUpload per request.
type Status struct {
	Enabled        bool     `json:"enabled"`
	Port           int      `json:"port"`
	KeepHTTP       bool     `json:"keep_http"`
	Mode           string   `json:"mode"`
	Hosts          []string `json:"hosts"`
	SuggestedHosts []string `json:"suggested_hosts"`
	URLs           []string `json:"urls"`
	Active         bool     `json:"active"`
	ExpiresAt      string   `json:"expires_at"`
	CAFingerprint  string   `json:"ca_fingerprint"`
	Message        string   `json:"message"`
	CustomReady    bool     `json:"custom_ready"`
	CanUpload      bool     `json:"can_upload"`
}

type Manager struct {
	mu      sync.Mutex
	dir     string
	logger  *slog.Logger
	host    string
	handler http.Handler
	cancel  context.CancelFunc
	state   state
	status  Status
	root    []byte
	live    *listener
	retired sync.WaitGroup
}

type listener struct {
	server *http.Server
	socket net.Listener
	cert   atomic.Pointer[tls.Certificate]
}

func New(dir string, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{dir: dir, logger: logger, status: Status{Port: 8443, KeepHTTP: true, Mode: "local", Hosts: []string{}, SuggestedHosts: []string{}, URLs: []string{}}}
}

// Start sets up the runtime before restoring a saved configuration. An unsuccessful
// restore still permits subsequent fixes through the HTTP management interface.
func (m *Manager) Start(ctx context.Context, httpAddr string, handler http.Handler) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil || handler == nil {
		return errors.New("HTTPS 服务初始化失败")
	}
	host, _, err := net.SplitHostPort(httpAddr)
	if err != nil {
		return errors.New("监听地址无效")
	}
	m.host = host
	m.handler = handler
	m.status.SuggestedHosts = suggestedHosts(host)
	m.status.Hosts = slices.Clone(m.status.SuggestedHosts)
	var run context.Context
	run, m.cancel = context.WithCancel(ctx)
	go m.renew(run)
	saved, err := load(m.dir)
	if err != nil {
		// A broken state file may have required HTTPS. Until it is repaired
		// only allow direct loopback recovery over the HTTP socket.
		m.status.Enabled, m.status.KeepHTTP = true, false
		m.status.Message = err.Error()
		return err
	}
	if saved == nil {
		return nil
	}
	m.state = *saved
	m.status = describe(*saved, m.status.SuggestedHosts)
	if err = m.apply(saved.Config); err != nil {
		m.status.Message = err.Error()
	}
	return err
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshot()
}
func (m *Manager) snapshot() Status {
	s := m.status
	s.Hosts = slices.Clone(s.Hosts)
	s.SuggestedHosts = slices.Clone(s.SuggestedHosts)
	s.URLs = slices.Clone(s.URLs)
	return s
}
func (m *Manager) RootDER() []byte { m.mu.Lock(); defer m.mu.Unlock(); return slices.Clone(m.root) }

func (m *Manager) Apply(cfg Config) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil {
		return m.snapshot(), errors.New("HTTPS 服务暂不可用")
	}
	err := m.apply(cfg)
	return m.snapshot(), err
}

// Prepare and validate a copy, reserve the socket before committing, then
// publish the complete state. Existing connections finish with the old key.
func (m *Manager) apply(cfg Config) error {
	next, cert, root, err := prepare(m.state, cfg, m.status.SuggestedHosts, time.Now())
	if err != nil {
		return err
	}
	status := describe(next, m.status.SuggestedHosts)
	if cfg.Enabled {
		status.URLs = urls(m.host, status.Hosts, cfg.Port)
		if len(status.URLs) == 0 {
			return errors.New("证书中没有与服务监听地址匹配的主机名或 IP")
		}
	}
	active := m.live
	if !cfg.Enabled {
		active = nil
	} else if active == nil || m.status.Port != cfg.Port {
		socket, err := net.Listen("tcp", net.JoinHostPort(m.host, strconv.Itoa(cfg.Port)))
		if err != nil {
			return errors.New("HTTPS 端口不可用，请检查端口占用和监听权限")
		}
		active = &listener{socket: socket, server: &http.Server{Handler: m.handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}}
	}
	if err := save(m.dir, next); err != nil {
		if active != nil && active != m.live {
			active.socket.Close()
		}
		return err
	}
	if active != nil {
		active.cert.Store(cert)
		status.Active = true
		status.ExpiresAt = cert.Leaf.NotAfter.UTC().Format(time.RFC3339)
		if status.Mode == "local" {
			status.CAFingerprint = fingerprint(root)
		}
	}
	old := m.live
	m.live = active
	m.state = next
	m.status = status
	m.root = root
	if active != old {
		if active != nil {
			go m.serve(active)
		}
		if old != nil {
			m.retire(old)
		}
	}
	return nil
}

func (m *Manager) serve(l *listener) {
	config := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return l.cert.Load(), nil }}
	err := l.server.Serve(tls.NewListener(l.socket, config))
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.live == l {
		m.logger.Error("HTTPS listener stopped", "error", err)
		m.status.Active = false
		m.status.URLs = []string{}
		m.status.Message = "HTTPS 监听中断，请检查配置后重新应用"
		m.live = nil
	}
}

// Do not wait for Shutdown in a request handled by that very server.
func (m *Manager) retire(l *listener) {
	l.socket.Close()
	m.retired.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if l.server.Shutdown(ctx) != nil {
			l.server.Close()
		}
	})
}

func (m *Manager) renew(ctx context.Context) {
	ticker := time.NewTicker(12 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.mu.Lock()
			if ctx.Err() == nil && m.live != nil && time.Until(m.live.cert.Load().Leaf.NotAfter) < 30*24*time.Hour {
				if m.state.Mode == "custom" {
					m.status.Message = "自定义证书即将过期或已过期，请及时更换"
				} else if err := m.apply(m.state.Config); err != nil {
					m.status.Message = err.Error()
					m.logger.Warn("HTTPS certificate renewal failed", "error", err)
				}
			}
			m.mu.Unlock()
		}
	}
}

func (m *Manager) Close(ctx context.Context) error {
	m.mu.Lock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.live != nil {
		m.retire(m.live)
		m.live = nil
	}
	m.status.Active = false
	m.status.URLs = []string{}
	m.mu.Unlock()
	done := make(chan struct{})
	go func() { m.retired.Wait(); close(done) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}
