package fleet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// Setting keys persisted in system_settings. The environment variables
// FACE_RECOGNITION_FLEET_ADDR / _HOSTS still bootstrap the first run, but the
// UI writes these so an operator no longer has to edit env vars and restart.
const (
	SettingEnabled = "fleet_enabled"
	SettingAddr    = "fleet_addr"
	SettingHosts   = "fleet_hosts"
)

// Config is the admin-editable fleet listener configuration.
type Config struct {
	Enabled bool   `json:"enabled"`
	Addr    string `json:"addr"`  // listen address, e.g. ":9444"
	Hosts   string `json:"hosts"` // comma-separated DNS names or IPs for the server cert SAN
}

// Manager owns the optional device listener and can start or stop it at
// runtime so the fleet feature is togglable from the UI without a restart.
// The CA directory is fixed at construction, so a stop/start cycle keeps the
// same authority and never orphans already-enrolled devices.
type Manager struct {
	mu        sync.Mutex
	baseCtx   context.Context
	dir       string
	db        *store.Store
	model     engine.Engine
	threshold float64
	config    Config
	hub       *Hub
}

// NewManager creates a stopped manager. Call Configure to bind the listener.
func NewManager(ctx context.Context, dir string, db *store.Store, model engine.Engine, threshold float64) *Manager {
	return &Manager{baseCtx: ctx, dir: dir, db: db, model: model, threshold: threshold}
}

// Config returns the effective configuration (a copy).
func (m *Manager) Config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.config
}

// Hub returns the live hub, or nil when the fleet listener is stopped.
func (m *Manager) Hub() *Hub {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hub
}

// ListeningAddr returns the bound listener address when running, else "".
func (m *Manager) ListeningAddr() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hub == nil {
		return ""
	}
	return m.hub.addr.String()
}

// Check reports why the configuration would refuse to run. It only validates
// shape and values; Configure performs the authoritative bind.
func (m *Manager) Check(cfg Config) error {
	cfg = normalizeConfig(cfg)
	if !cfg.Enabled {
		return nil
	}
	if strings.TrimSpace(cfg.Addr) == "" {
		return errors.New("设备服务地址不能为空（示例：:9444）")
	}
	return validateHosts(cfg.Hosts)
}

// Configure applies a new configuration. Disabling stops the listener;
// enabling starts it; changing the address or hosts restarts it. It does not
// persist the configuration (see SaveSettings).
func (m *Manager) Configure(cfg Config) error {
	cfg = normalizeConfig(cfg)
	if err := m.Check(cfg); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !cfg.Enabled {
		m.stopLocked()
		m.config = cfg
		return nil
	}
	if m.hub != nil && (m.config.Addr != cfg.Addr || m.config.Hosts != cfg.Hosts) {
		m.stopLocked()
	}
	if m.hub == nil {
		hub, err := Start(m.baseCtx, cfg.Addr, cfg.Hosts, m.dir, m.db, m.model, m.threshold)
		if err != nil {
			return err
		}
		m.hub = hub
	}
	m.config = cfg
	return nil
}

// Close stops the listener. Safe to call repeatedly.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked()
}

func (m *Manager) stopLocked() {
	if m.hub != nil {
		m.hub.Close()
		m.hub = nil
	}
}

func normalizeConfig(cfg Config) Config {
	cfg.Addr = strings.TrimSpace(cfg.Addr)
	cfg.Hosts = strings.TrimSpace(cfg.Hosts)
	return cfg
}

// validateHosts mirrors the SAN validation in authority.sign: each entry is a
// valid IP address or a DNS name without wildcards, slashes, colons or spaces.
func validateHosts(hosts string) error {
	if hosts == "" {
		return nil
	}
	for _, raw := range strings.Split(hosts, ",") {
		host := strings.TrimSpace(raw)
		if ip := net.ParseIP(host); ip != nil {
			continue
		}
		if host == "" || strings.ContainsAny(host, "*/: ") {
			return fmt.Errorf("设备服务地址包含无效主机 %q（填写客户端访问的域名或 IP）", host)
		}
	}
	return nil
}

// LoadSettings reads the fleet configuration with safe defaults.
func LoadSettings(ctx context.Context, db *store.Store) Config {
	return Config{
		Enabled: db.GetSettingBool(ctx, SettingEnabled, false),
		Addr:    db.GetSettingString(ctx, SettingAddr, ""),
		Hosts:   db.GetSettingString(ctx, SettingHosts, ""),
	}
}

// SaveSettings persists the fleet configuration.
func SaveSettings(ctx context.Context, db *store.Store, cfg Config) error {
	return db.UpdateSettings(ctx, store.Settings{
		SettingEnabled: cfg.Enabled,
		SettingAddr:    cfg.Addr,
		SettingHosts:   cfg.Hosts,
	})
}
