package scheduler

import (
	"crypto/rand"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// ReidInfo is the owner-visible evidence of the trusted-person session. It
// carries no account identifier, name or embedding.
type ReidInfo struct {
	TrustedPresent   bool        `json:"trusted_present"`
	SessionActive    bool        `json:"session_active"`
	SessionSince     string      `json:"session_since,omitempty"`
	GallerySize      int         `json:"gallery_size"`
	ReidSimilarity   *float64    `json:"reid_similarity"`
	ReidScores       []*float64  `json:"reid_scores"`
	MatchedPerson    *int        `json:"matched_person"`
	ReidLowThreshold float64     `json:"reid_low_threshold"`
	ReidReason       string      `json:"reid_reason"`
	SessionMode      bool        `json:"session_mode"`
	RegionBox        *[4]float32 `json:"region_box"`
	RegionThreshold  float64     `json:"region_threshold,omitempty"`
}

// Analysis never carries a user identifier, embedding or JPEG in JSON. Faces
// describe trust for this desktop, not membership of the whole directory.
type Analysis struct {
	ReidInfo
	State      string             `json:"state"`
	Running    bool               `json:"running"`
	HasFrame   bool               `json:"has_frame"`
	ID         string             `json:"analysis_id,omitempty"`
	At         string             `json:"last_analysis_at,omitempty"`
	Width      int                `json:"frame_width"`
	Height     int                `json:"frame_height"`
	Faces      []Detection        `json:"faces"`
	Persons    []engine.PersonBox `json:"persons"`
	Known      int                `json:"known_faces"`
	Unknown    int                `json:"unknown_faces"`
	Trigger    string             `json:"trigger"`
	Reason     string             `json:"reason"`
	Triggering bool               `json:"triggering"`
	Deadline   string             `json:"lock_deadline,omitempty"`
	Cooldown   string             `json:"cooldown_until,omitempty"`
}
type Detection struct {
	Status     string     `json:"status"`
	Box        [4]float32 `json:"bbox_xyxy"`
	Similarity *float64   `json:"similarity,omitempty"`
	// Name is the matched person's name. It is populated for the admin view
	// only; the API strips it for device owners. Never serialized for owners.
	Name     string `json:"name,omitempty"`
	identity int64  // internal: account id (positive) or employee id (negative)
}

type preview struct {
	latest Analysis
	// Pin only the JPEG requested by the owner, so a subsequent inference
	// cannot pair new pixels with the previous face boxes. Never archive frames.
	jpeg, pinned []byte
	pinnedID     string
	pinnedAt     time.Time
	until        time.Time
	expiry       *time.Timer
}

func (v verdict) reason() string {
	if v.trusted || v.TrustedPresent {
		return "trusted"
	}
	if v.stranger {
		return "untrusted"
	}
	return "no_face"
}

func (g *Guard) clearPreviewLocked() {
	if g.preview.expiry != nil {
		g.preview.expiry.Stop()
	}
	g.preview = preview{}
}
func (g *Guard) publishLocked(at time.Time, v verdict) {
	if time.Now().After(g.preview.until) {
		return
	}
	p := g.device.Policy
	a := Analysis{
		State: "guarding", Running: true, HasFrame: true,
		ID: rand.Text(), At: at.UTC().Format(time.RFC3339Nano),
		Width: v.width, Height: v.height, Faces: v.faces,
		ReidInfo: v.ReidInfo,
		Persons:  append([]engine.PersonBox{}, v.persons...),
		Trigger:  p.Trigger, Reason: v.reason(), Triggering: !g.since.IsZero(),
	}
	for _, f := range v.faces {
		if f.Status == "known" {
			a.Known++
		} else {
			a.Unknown++
		}
	}
	if a.Triggering {
		a.Deadline = g.since.Add(time.Duration(p.LockAfterSeconds) * time.Second).UTC().Format(time.RFC3339Nano)
	}
	g.preview.latest = a
	g.preview.jpeg = v.jpeg // dequeued input is immutable, no buffer reuse
}

func (g *Guard) Analysis() Analysis {
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	if !g.live() {
		return Analysis{State: "offline"}
	}
	// No extra JPEG retained on unattended devices. Let the short viewing
	// lease lapse when the dialog closes, even if the stream itself stalls.
	g.preview.until = time.Now().Add(4 * time.Second)
	if g.preview.expiry == nil {
		g.preview.expiry = time.AfterFunc(4*time.Second, func() {
			g.s.mu.Lock()
			defer g.s.mu.Unlock()
			if !time.Now().Before(g.preview.until) {
				g.clearPreviewLocked()
			}
		})
	} else {
		g.preview.expiry.Reset(4 * time.Second)
	}
	a := g.preview.latest
	if g.state == "error" || time.Since(g.last) > maxGap {
		g.preview.latest = Analysis{}
		g.preview.jpeg, g.preview.pinned = nil, nil
		return Analysis{Running: true, State: "error"}
	}
	if a.ID == "" {
		return Analysis{Running: true, State: "connecting"}
	}
	if !g.cooldown.IsZero() {
		a.Cooldown = g.cooldown.UTC().Format(time.RFC3339Nano)
	}
	g.preview.pinned, g.preview.pinnedID, g.preview.pinnedAt = g.preview.jpeg, a.ID, g.last
	return a
}
func (g *Guard) Frame(id string) []byte {
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	if !g.live() || g.state != "guarding" || id == "" || id != g.preview.pinnedID || time.Since(g.preview.pinnedAt) > maxGap {
		return nil
	}
	return g.preview.pinned
}
