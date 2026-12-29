// Package scheduler shares a single inference worker across fleet cameras.
package scheduler

import (
	"container/list"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/guard"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

const (
	maxGuards = 64
	maxJPEG   = 2 << 20
	// Allow jitter and one missed sample at the slowest supported rate (1 FPS).
	maxGap = 2500 * time.Millisecond
)

// Scheduler owns neither the database nor the model. Cancel ctx to stop it.
type Scheduler struct {
	ctx       context.Context
	db        *store.Store
	model     engine.Engine
	threshold float64
	person    engine.PersonDetectorProvider
	reid      engine.PersonReidProvider
	// labeler learns whole-body appearance galleries and labels bodies with
	// names for the fleet identity scope. Shared across devices.
	labeler *guard.BodyLabeler
	notify  chan struct{}
	wg      sync.WaitGroup

	// Protects the queue and all mutable guard state. Never held for I/O,
	// image decoding, inference or command delivery.
	mu     sync.Mutex
	active map[int64]*Guard
	ready  list.List
}

// Guard is a single connection and policy generation, never reused.
type Guard struct {
	s       *Scheduler
	ctx     context.Context
	cancel  context.CancelFunc
	device  store.Device
	command func(context.Context, string, store.DeviceDecision) error

	queued                *list.Element
	pending               []byte
	arrival               time.Time
	state                 string
	busy                  bool
	last, since, cooldown time.Time
	autoLocked            bool
	preview               preview
	session               guard.ReidSession
}

func New(ctx context.Context, db *store.Store, model engine.Engine, threshold float64) *Scheduler {
	s := &Scheduler{ctx: ctx, db: db, model: model, threshold: threshold,
		labeler: guard.NewBodyLabeler("fleet"),
		active:  make(map[int64]*Guard), notify: make(chan struct{}, 1)}
	if provider, ok := model.(engine.PersonDetectorProvider); ok {
		s.person = provider
	}
	if provider, ok := model.(engine.PersonReidProvider); ok {
		s.reid = provider
	}
	s.wg.Add(1)
	go s.run()
	return s
}

// Wait drains in-flight work after cancellation, before the model is closed.
func (s *Scheduler) Wait() { s.wg.Wait() }

// Attach replaces any previous generation for this device. At capacity or
// on invalid input it returns nil, so the hub can stop unused video.
func (s *Scheduler) Attach(ctx context.Context, d store.Device, command func(context.Context, string, store.DeviceDecision) error) *Guard {
	ctx, cancel := context.WithCancel(ctx)
	d.Policy.TrustedUserIDs = slices.Clone(d.Policy.TrustedUserIDs)
	g := &Guard{s: s, ctx: ctx, cancel: cancel, device: d, command: command, state: "connecting", last: time.Now()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.active[d.ID]; old != nil {
		old.closeLocked()
	}
	if len(s.active) >= maxGuards || d.Revoked || d.ID <= 0 || d.OwnerID <= 0 || !d.Policy.Enabled ||
		d.Policy.CameraID == "" || command == nil || ctx.Err() != nil || s.ctx.Err() != nil ||
		s.model == nil || s.db == nil || !(s.threshold > 0 && s.threshold <= 1) {
		cancel()
		return nil
	}
	s.active[d.ID] = g
	stop := context.AfterFunc(s.ctx, cancel)
	context.AfterFunc(ctx, func() {
		stop()
		g.Close()
	})
	return g
}

func (g *Guard) live() bool {
	return g.ctx.Err() == nil && g.s.ctx.Err() == nil
}

func (g *Guard) Close() {
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	g.closeLocked()
}

func (g *Guard) closeLocked() {
	g.cancel()
	g.clearPreviewLocked()
	g.discardLocked()
	if g.s.active[g.device.ID] == g {
		delete(g.s.active, g.device.ID)
	}
}

func (g *Guard) discardLocked() {
	if g.queued != nil {
		g.s.ready.Remove(g.queued)
		g.queued, g.pending = nil, nil
	}
}

func (g *Guard) State() string {
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	if !g.live() || time.Since(g.last) > maxGap {
		return "error"
	}
	return g.state
}

// Offer copies only the latest JPEG. Replacing a queued frame never changes
// queue position; a hot camera must rejoin at the tail after each turn.
func (g *Guard) Offer(jpeg []byte) {
	s := g.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if !g.live() || g.busy {
		return // require new evidence after the command acknowledgement
	}
	g.arrival = time.Now()
	if len(jpeg) > maxJPEG {
		jpeg = nil // process as a failed observation, breaking the streak
	}
	g.pending = append(g.pending[:0], jpeg...)
	if g.queued == nil {
		g.queued = s.ready.PushBack(g)
		select {
		case s.notify <- struct{}{}:
		default:
		}
	}
}

func (s *Scheduler) run() {
	defer s.wg.Done()
	for {
		s.mu.Lock()
		if s.ctx.Err() != nil {
			for _, g := range s.active {
				g.closeLocked()
			}
			s.mu.Unlock()
			return
		}
		e := s.ready.Front()
		if e == nil {
			s.mu.Unlock()
			select {
			case <-s.notify:
			case <-s.ctx.Done():
			}
			continue
		}
		g := s.ready.Remove(e).(*Guard)
		data, at := g.pending, g.arrival
		g.queued, g.pending = nil, nil
		s.mu.Unlock()

		if g.live() && time.Since(at) <= maxGap {
			v, err := g.analyze(data, at)
			g.observe(at, v, err)
		} else {
			g.observe(at, verdict{}, context.DeadlineExceeded)
		}
	}
}

func (g *Guard) observe(at time.Time, v verdict, err error) {
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	if !g.live() {
		return
	}
	if err != nil || time.Since(at) > maxGap {
		g.session.Reset()
		g.state, g.since, g.autoLocked = "error", time.Time{}, false
		return
	}
	if at.Sub(g.last) > maxGap {
		g.session.Reset()
		g.since, g.autoLocked = time.Time{}, false
	}
	g.state, g.last = "guarding", at
	p := g.device.Policy
	var action string
	if !v.triggered(p.Trigger) {
		g.since = time.Time{}
		// Do not wake from a superseded frame: the pending image might
		// already contain a stranger.
		if p.WakeOnTrusted && g.autoLocked && v.trusted && !v.stranger && g.queued == nil {
			action = "wake"
		}
	} else if g.since.IsZero() {
		g.since = at
	} else if at.Sub(g.since) >= time.Duration(p.LockAfterSeconds)*time.Second && !at.Before(g.cooldown) {
		action = "lock"
	}
	g.publishLocked(at, v)
	if action != "" {
		// Evidence received before the lock acknowledgement must never
		// be interpreted as the trusted person's return afterwards.
		g.discardLocked()
		g.busy = true
		g.s.wg.Add(1)
		var decision store.DeviceDecision
		if action == "lock" {
			reidReason := ""
			if v.SessionMode {
				reidReason = v.ReidReason
			}
			decision = store.DeviceDecision{Trigger: p.Trigger, Reason: v.reason(), ElapsedMS: at.Sub(g.since).Milliseconds(), LockAfterSeconds: p.LockAfterSeconds, ReidReason: reidReason}
		}
		go g.issue(action, at, decision)
	}
}

// A slow device must not occupy the inference worker. At most one command
// can be outstanding for a guard; only its own successful lock arms wake.
func (g *Guard) issue(action string, at time.Time, decision store.DeviceDecision) {
	defer g.s.wg.Done()
	ctx, cancel := context.WithDeadline(g.ctx, at.Add(maxGap))
	defer cancel()
	err := ctx.Err()
	if err == nil && g.live() {
		err = g.command(ctx, action, decision)
	}
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	if !g.live() {
		return
	}
	g.busy, g.since = false, time.Time{}
	g.autoLocked = false
	if err != nil || ctx.Err() != nil || time.Since(at) > maxGap {
		g.state = "error"
		return
	}
	if action == "lock" {
		g.autoLocked = true
		g.cooldown = time.Now().Add(time.Duration(g.device.Policy.CooldownSeconds) * time.Second)
	}
}
