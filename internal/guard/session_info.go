package guard

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"
)

// SessionInfo is evidence, not a biometric template. Scores retain detector order;
// a nil score means that the body was not compared, not a zero similarity.
type SessionInfo struct {
	RegionBox        *[4]float32 `json:"region_box"`
	RegionThreshold  float64     `json:"region_threshold"`
	SessionSince     string      `json:"session_since"`
	GallerySize      int         `json:"gallery_size"`
	ReidReason       string      `json:"reid_reason"`
	ReidScores       []*float64  `json:"reid_scores"`
	MatchedPerson    *int        `json:"matched_person"`
	ReidLowThreshold float64     `json:"reid_low_threshold"`
	SessionMode      bool        `json:"session_mode"`
}

type analysisKey struct{}
type analysisContext struct {
	at    time.Time
	epoch uint64
	reset func()
}

var nextEpoch atomic.Uint64

func (a *analysisContext) clear() {
	if a.reset != nil {
		a.reset()
		a.reset = nil
	}
}

func sessionEpoch(ctx context.Context) uint64 {
	if a, ok := ctx.Value(analysisKey{}).(*analysisContext); ok {
		return a.epoch
	}
	return 0
}

func registerSessionReset(ctx context.Context, reset func()) {
	if a, ok := ctx.Value(analysisKey{}).(*analysisContext); ok {
		a.reset = reset
	}
}

type scoreSample struct {
	At    string   `json:"at"`
	Score *float64 `json:"score"`
}
type transition struct {
	At     string `json:"at"`
	Reason string `json:"reason"`
}
type Diagnostics struct {
	AnalysisID     string        `json:"analysis_id"`
	FrameWidth     int           `json:"frame_width"`
	FrameHeight    int           `json:"frame_height"`
	LockDeadline   string        `json:"lock_deadline"`
	CooldownUntil  string        `json:"cooldown_until"`
	DecisionReason string        `json:"decision_reason"`
	History        []scoreSample `json:"history"`
	Timeline       []transition  `json:"timeline"`
}
type analyzedFrame struct {
	id   string
	jpeg []byte
}

// AnalyzedFrame never substitutes a newer image for an expired analysis.
func (m *Manager) AnalyzedFrame(id string) ([]byte, bool) {
	m.mu.Lock()
	r := m.run
	m.mu.Unlock()
	if r == nil || id == "" {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.previews {
		if f.id == id {
			return append([]byte(nil), f.jpeg...), true
		}
	}
	return nil, false
}

var reasoning = map[string]string{
	"face_seed":            "受信人脸确认，建立外貌档案",
	"face_update":          "人脸确认，已与历史外貌比对",
	"face_only":            "人脸确认，本帧仅依据人脸",
	"match":                "人体外貌与会话匹配",
	"uncertain":            "外貌匹配不稳定，等待确认",
	"mismatch":             "外貌不匹配，疑似换人",
	"missing":              "未检测到受信人的身体",
	"region_match":         "人体漏检，历史区域外貌匹配且有局部活动",
	"region_static":        "历史区域缺少近期活动，无法确认在场",
	"region_low":           "历史区域外貌匹配不足",
	"no_session":           "等待受信人脸确认",
	"eyes_closed":          "已确认闭眼",
	"reid_unavailable":     "外貌模型不可用，仅依据人脸",
	"detector_unavailable": "人体检测不可用，仅依据人脸",
	"inference_error":      "本帧无法完成外貌比对",
	"disabled":             "未使用外貌跟踪",
	"expired":              "持续未确认受信人，会话结束",
}

func precise(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func (d *Diagnostics) note(now time.Time, text string) {
	if d.DecisionReason == text {
		return
	}
	d.DecisionReason = text
	if len(d.Timeline) >= 32 {
		d.Timeline = d.Timeline[1:]
	}
	d.Timeline = append(d.Timeline, transition{precise(now), text})
}

// Called under run.mu. Keep only a short window of immutable JPEGs and scalar observations.
func (r *run) publish(now time.Time, frame []byte, w, h int, result decision) {
	d := &r.diagnostics
	v := r.verdict
	d.AnalysisID = fmt.Sprintf("%d-%d", r.epoch, r.analyzedSeq)
	d.FrameWidth = w
	d.FrameHeight = h
	copy(r.previews[1:], r.previews[:])
	r.previews[0] = analyzedFrame{d.AnalysisID, frame}
	d.LockDeadline = precise(result.Deadline)
	d.CooldownUntil = ""
	if now.Before(r.tracker.cooldownUntil) {
		d.CooldownUntil = precise(r.tracker.cooldownUntil)
	}
	cutoff := precise(now.Add(-time.Minute))
	for len(d.History) > 0 && (d.History[0].At < cutoff || len(d.History) >= 120) {
		d.History = d.History[1:]
	}
	d.History = append(d.History, scoreSample{precise(now), v.ReidSimilarity})
	text := reasoning[v.ReidReason]
	if text == "" {
		text = "本帧分析完成"
	}
	if v.SessionActive && v.TrustedName != "" {
		text = v.TrustedName + " · " + text
	}
	switch {
	case result.Lock:
		text += "，请求锁屏"
	case result.Armed && d.CooldownUntil != "":
		text += "，锁屏冷却中"
	case result.Armed:
		text += "，正在计时"
	default:
		text += "，未触发锁屏"
	}
	d.note(now, text)
}

// A lock ends trust, but the last analyzed image and scores still explain why it fired.
func (r *run) endTrust(now time.Time, reason string) {
	r.tracker = tracker{cooldownUntil: r.tracker.cooldownUntil}
	r.epoch = nextEpoch.Add(1)
	r.verdict.TrustedName = ""
	r.verdict.TrustedPresent = false
	r.verdict.SessionActive = false
	r.verdict.SessionSince = ""
	r.verdict.MatchedPerson = nil
	r.verdict.GallerySize = 0
	r.diagnostics.LockDeadline = ""
	r.armed = false
	r.streakSince = time.Time{}
	r.diagnostics.note(now, reason)
}

func (r *run) invalidate(now time.Time, reason string) {
	r.endTrust(now, reason)
	r.verdict = Verdict{}
	r.previews = [4]analyzedFrame{}
	r.diagnostics.AnalysisID = ""
	r.diagnostics.History = nil
	r.lastAnalysisAt = time.Time{}
}
