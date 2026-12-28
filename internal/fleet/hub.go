// Package fleet serves outbound desktop sessions. Unlike the legacy guard,
// these sessions never share a camera provider or a desktop control target.
package fleet

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/fleet/pb"
	"github.com/LinuxSuRen/face-recognition-server/internal/fleet/scheduler"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

type Status struct {
	Online       bool     `json:"online"`
	Capabilities []string `json:"capabilities"`
	Cameras      []string `json:"cameras"`
	State        string   `json:"state"`
	LastSeen     string   `json:"last_seen"`
	Locked       *bool    `json:"locked,omitempty"`
}

type Hub struct {
	pb.UnimplementedFleetServer
	addr      net.Addr
	ca        *authority
	db        *store.Store
	scheduler *scheduler.Scheduler
	server    *grpc.Server
	cancel    context.CancelFunc
	mu        sync.Mutex
	sessions  map[int64]*session
}

func Start(ctx context.Context, addr, hosts, dir string, db *store.Store, model engine.Engine, threshold float64) (*Hub, error) {
	ca, err := loadAuthority(dir)
	if err != nil {
		return nil, err
	}
	cfg, err := ca.transport(hosts)
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)), grpc.MaxRecvMsgSize((2<<20)+1024), grpc.MaxConcurrentStreams(4), grpc.ConnectionTimeout(10*time.Second), grpc.WaitForHandlers(true))
	h := &Hub{addr: l.Addr(), db: db, ca: ca, cancel: cancel, server: server, scheduler: scheduler.New(ctx, db, model, threshold), sessions: make(map[int64]*session)}
	pb.RegisterFleetServer(server, h)
	go func() {
		if err := server.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			slog.Error("[fleet] serve failed", "error", err)
		}
	}()
	slog.Info("[fleet] accepting desktop connections", "addr", l.Addr())
	return h, nil
}
func (h *Hub) Close()                   { h.cancel(); h.server.Stop(); h.scheduler.Wait() }
func (h *Hub) lookup(id int64) *session { h.mu.Lock(); defer h.mu.Unlock(); return h.sessions[id] }
func (h *Hub) Status(id int64) Status {
	if s := h.lookup(id); s != nil {
		return s.snapshot()
	}
	return Status{State: "offline", Cameras: []string{}, Capabilities: []string{}}
}
func (h *Hub) Apply(id int64) {
	if s := h.lookup(id); s != nil {
		// Immediately invalidate in-flight actions before re-reading the policy.
		s.invalidate()
		select {
		case s.refresh <- struct{}{}:
		default:
		}
	}
}

var errUnavailable = errors.New("device unavailable")

func (h *Hub) Control(ctx context.Context, id int64, action string) error {
	if action != "lock" && action != "wake" {
		return errUnavailable
	}
	s := h.lookup(id)
	if s == nil {
		h.audit(id, action+"_failed")
		return errUnavailable
	}
	return s.control(ctx, action, false, store.DeviceDecision{})
}
func (h *Hub) audit(id int64, kind string) { h.auditDecision(id, kind, store.DeviceDecision{}) }
func (h *Hub) auditDecision(id int64, kind string, decision store.DeviceDecision) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h.db.AddDeviceDecision(ctx, id, kind, decision); err != nil {
		slog.Warn("[fleet] audit unavailable", "device", id, "kind", kind, "error", err)
	}
}
func (h *Hub) Connect(stream grpc.BidiStreamingServer[pb.Report, pb.Command]) error {
	p, ok := peer.FromContext(stream.Context())
	if !ok {
		return missingIdentity()
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(tlsInfo.State.VerifiedChains) == 0 {
		return missingIdentity()
	}
	leaf := tlsInfo.State.VerifiedChains[0][0]
	d, err := h.db.DeviceBySerial(stream.Context(), leaf.SerialNumber.Text(16))
	if err != nil {
		return missingIdentity()
	}
	ctx, cancel := context.WithDeadline(stream.Context(), leaf.NotAfter)
	defer cancel()
	s := &session{hub: h, id: d.ID, serial: d.Serial, ctx: ctx, cancel: cancel, refresh: make(chan struct{}, 1), out: make(chan outbound, 8), pending: make(map[string]chan bool)}
	h.mu.Lock()
	if h.sessions[d.ID] != nil {
		h.mu.Unlock()
		return status.Error(codes.AlreadyExists, "device already online")
	}
	h.sessions[d.ID] = s
	h.mu.Unlock()
	defer func() {
		cancel()
		s.invalidate()
		h.mu.Lock()
		delete(h.sessions, d.ID)
		h.mu.Unlock()
		if s.snapshot().Online {
			h.audit(d.ID, "offline")
		}
	}()
	return s.run(stream)
}
func missingIdentity() error {
	return status.Error(codes.Unauthenticated, "active device certificate required")
}

func (h *Hub) Analysis(id int64) scheduler.Analysis {
	s := h.lookup(id)
	if s == nil {
		return scheduler.Analysis{State: "offline"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guard == nil {
		return scheduler.Analysis{State: s.status.State}
	}
	return s.guard.Analysis()
}
func (h *Hub) Frame(id int64, analysisID string) []byte {
	s := h.lookup(id)
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guard == nil {
		return nil
	}
	return s.guard.Frame(analysisID)
}
