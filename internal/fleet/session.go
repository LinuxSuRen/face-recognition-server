package fleet

import (
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/LinuxSuRen/face-recognition-server/internal/fleet/pb"
	"github.com/LinuxSuRen/face-recognition-server/internal/fleet/scheduler"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type outbound struct {
	ctx context.Context
	cmd *pb.Command
}

type session struct {
	hub        *Hub
	id         int64
	serial     string
	ctx        context.Context
	cancel     context.CancelFunc
	refresh    chan struct{}
	out        chan outbound
	mu         sync.Mutex
	status     Status
	pending    map[string]chan bool
	guard      *scheduler.Guard
	generation uint64
	configID   string
	// Only run updates lastCapture and retry.
	lastCapture int64
	retry       bool
}

func (s *session) snapshot() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	if s.guard != nil {
		st.State = s.guard.State()
	}
	return st
}
func (s *session) invalidate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation++
	s.configID = ""
	if s.guard != nil {
		s.guard.Close()
		s.guard = nil
	}
	s.status.State = "connecting"
}

func (s *session) queue(ctx context.Context, c *pb.Command) bool {
	select {
	case s.out <- outbound{ctx, c}:
		return true
	default:
		return false
	}
}

// A blocked send must not prevent the receive loop expiring this session.
func (s *session) write(stream grpc.BidiStreamingServer[pb.Report, pb.Command]) {
	defer s.cancel()
	for {
		select {
		case <-s.ctx.Done():
			return
		case req := <-s.out:
			if req.ctx.Err() != nil || s.ctx.Err() != nil {
				continue
			}
			if err := stream.Send(req.cmd); err != nil {
				return
			}
		}
	}
}
func (s *session) control(parent context.Context, action string, auto bool, decision store.DeviceDecision) (err error) {
	defer func() {
		kind := action
		if auto {
			kind = "auto_" + kind
		}
		if err != nil {
			kind += "_failed"
		}
		s.hub.auditDecision(s.id, kind, decision)
	}()
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if _, err := s.hub.db.DeviceBySerial(ctx, s.serial); err != nil {
		if ctx.Err() == nil {
			s.cancel()
		}
		return errUnavailable
	}
	id := rand.Text()
	done := make(chan bool, 1)
	s.mu.Lock()
	if !s.status.Online || !slices.Contains(s.status.Capabilities, action) || len(s.pending) > 0 || ctx.Err() != nil || s.ctx.Err() != nil {
		s.mu.Unlock()
		return errUnavailable
	}
	s.pending[id] = done
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.pending, id); s.mu.Unlock() }()
	expiry, _ := ctx.Deadline()
	if !s.queue(ctx, &pb.Command{RequestId: id, Action: action, ExpiresMs: expiry.UnixMilli()}) {
		return errUnavailable
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ctx.Done():
		return errUnavailable
	case ok := <-done:
		if !ok {
			return errUnavailable
		}
		return nil
	}
}
func (s *session) configure() error {
	s.invalidate()
	s.mu.Lock()
	generation := s.generation
	s.mu.Unlock()
	d, err := s.hub.db.DeviceBySerial(s.ctx, s.serial)
	if err != nil {
		return missingIdentity()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if generation != s.generation {
		return nil
	} // another refresh is queued
	s.lastCapture = 0
	s.retry = false
	cmd := &pb.Command{RequestId: rand.Text(), Action: "configure"}
	s.configID = cmd.RequestId
	s.status.State = "idle"
	if d.Policy.Enabled {
		s.status.State = "error"
		if supports(s.status, d.Policy) {
			s.guard = s.hub.scheduler.Attach(s.ctx, d, func(ctx context.Context, a string, decision store.DeviceDecision) error {
				return s.control(ctx, a, true, decision)
			})
			if s.guard != nil {
				cmd.CameraId = d.Policy.CameraID
				cmd.Fps = int32(d.Policy.FPS)
			}
		}
		s.retry = s.guard == nil
	}
	if !s.queue(s.ctx, cmd) {
		return status.Error(codes.ResourceExhausted, "device slow")
	}
	return nil
}
func supports(st Status, p store.DevicePolicy) bool {
	return slices.Contains(st.Cameras, p.CameraID) && slices.Contains(st.Capabilities, "camera") && slices.Contains(st.Capabilities, "lock") && (!p.WakeOnTrusted || slices.Contains(st.Capabilities, "wake"))
}
func (s *session) info(info *pb.Info) error {
	if len(info.Cameras) > 64 || len(info.Capabilities) > 32 {
		return status.Error(codes.InvalidArgument, "invalid device info")
	}
	available := []string{}
	for _, a := range []string{"camera", "lock", "locked", "wake"} {
		if slices.Contains(info.Capabilities, a) {
			available = append(available, a)
		}
	}
	cams := []string{}
	for _, c := range info.Cameras {
		if len(c) > 512 || strings.TrimSpace(c) == "" || strings.IndexFunc(c, unicode.IsControl) >= 0 {
			return status.Error(codes.InvalidArgument, "invalid camera")
		}
		if !slices.Contains(cams, c) {
			cams = append(cams, c)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.Capabilities = available
	s.status.Locked = nil
	if slices.Contains(available, "locked") {
		s.status.Locked = info.Locked
	}
	s.status.Cameras = cams
	s.status.Online = true
	s.status.LastSeen = time.Now().UTC().Format(time.RFC3339)
	return nil
}
func (s *session) result(r *pb.Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.RequestId != "" && r.RequestId == s.configID && !r.Ok {
		if s.guard != nil {
			s.guard.Close()
			s.guard = nil
		}
		s.status.State = "error"
		s.retry = true
	}
	if pending := s.pending[r.RequestId]; pending != nil {
		select {
		case pending <- r.Ok:
		default:
		}
	}
}
func (s *session) frame(f *pb.Frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guard == nil || s.configID != f.ConfigurationId || len(f.Jpeg) > 2<<20 {
		return
	}
	age := time.Since(time.UnixMilli(f.CapturedMs))
	if age > 2500*time.Millisecond || age < -time.Second || f.CapturedMs <= s.lastCapture {
		return
	}
	s.lastCapture = f.CapturedMs
	s.guard.Offer(f.Jpeg)
}
func (s *session) run(stream grpc.BidiStreamingServer[pb.Report, pb.Command]) error {
	go s.write(stream)
	reports := make(chan *pb.Report)
	go func() {
		defer close(reports)
		for {
			msg, err := stream.Recv()
			if err != nil {
				return
			}
			select {
			case reports <- msg:
			case <-s.ctx.Done():
				return
			}
		}
	}()
	silence := time.NewTimer(15 * time.Second)
	defer silence.Stop()
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	initialized := false
	for {
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-silence.C:
			return status.Error(codes.DeadlineExceeded, "missing heartbeat")
		case <-ticker.C:
			if !s.queue(s.ctx, &pb.Command{Action: "ping"}) {
				return status.Error(codes.ResourceExhausted, "device slow")
			}
			if _, err := s.hub.db.DeviceBySerial(s.ctx, s.serial); err != nil {
				return missingIdentity()
			}
		case <-s.refresh:
			if initialized {
				if err := s.configure(); err != nil {
					return err
				}
			}
		case r, ok := <-reports:
			if !ok {
				return nil
			}
			if !initialized {
				if r.GetHello() == nil {
					return status.Error(codes.InvalidArgument, "hello required")
				}
				if err := s.info(r.GetHello()); err != nil {
					return err
				}
				initialized = true
				silence.Reset(35 * time.Second)
				s.hub.audit(s.id, "online")
				if err := s.configure(); err != nil {
					return err
				}
				continue
			}
			switch body := r.Body.(type) {
			case *pb.Report_Heartbeat:
				before := s.snapshot()
				if err := s.info(body.Heartbeat); err != nil {
					return err
				}
				silence.Reset(35 * time.Second)
				after := s.snapshot()
				if s.retry || !slices.Equal(before.Capabilities, after.Capabilities) || !slices.Equal(before.Cameras, after.Cameras) {
					if err := s.configure(); err != nil {
						return err
					}
				}
			case *pb.Report_Result:
				s.result(body.Result)
			case *pb.Report_Frame:
				s.frame(body.Frame)
			default:
				return status.Error(codes.InvalidArgument, "invalid report")
			}
		}
	}
}
