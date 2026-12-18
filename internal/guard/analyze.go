package guard

import (
	"context"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// Analyzer turns one camera frame into a guard verdict.
type Analyzer func(ctx context.Context, img *engine.Image) (Verdict, error)

// FaceAnalyzer matches the faces of a frame against every enrolled face: the
// enabled employees of the face library and the enabled platform accounts
// that bound a face under "我的人脸". Both sources count as "自己人".
type FaceAnalyzer struct {
	engine     engine.Engine
	store      *store.Store
	thresholds recognizer.Thresholds
}

// eyesOpenSupported reports whether the engine can classify eye state.
func (a *FaceAnalyzer) eyesOpenSupported() bool {
	provider, ok := a.engine.(engine.EyeStateProvider)
	return ok && provider.EyesOpenSupported()
}

// NewFaceAnalyzer builds the production analyzer from the live engine and
// the face registry.
func NewFaceAnalyzer(eng engine.Engine, st *store.Store, thresholds recognizer.Thresholds) Analyzer {
	if eng == nil || st == nil {
		return nil
	}
	analyzer := &FaceAnalyzer{engine: eng, store: st, thresholds: thresholds}
	return analyzer.analyze
}

// analyze extracts the faces of one frame and classifies each one.
//
// The guard is stricter than the interactive recognition view: a similarity
// between the unknown and known thresholds is a suspicious near-miss, so it
// counts as a stranger and can arm the lock. Only a similarity at or above
// the known threshold is a trusted face.
func (a *FaceAnalyzer) analyze(ctx context.Context, img *engine.Image) (Verdict, error) {
	faces, err := a.engine.Extract(img)
	if err != nil {
		return Verdict{}, err
	}
	templates, err := a.store.ListGuardTemplates(ctx)
	if err != nil {
		return Verdict{}, err
	}
	// only the configured trust set may be recognised as "known": with an
	// allowlist everybody else is a stranger for the guard
	policy := LoadTrustPolicy(ctx, a.store)
	// eyesRequired is only meaningful when the engine actually loaded the eye
	// classifier; otherwise the setting is ignored (Check prevents enabling
	// it, and a service started without the model must not lock everybody).
	eyesRequired := LoadSettings(ctx, a.store).RequireEyesOpen && a.eyesOpenSupported()
	version := a.engine.ModelVersion()
	index := make([]recognizer.Template, 0, len(templates))
	for _, template := range templates {
		if template.ModelVersion != version || len(template.Embedding) == 0 {
			continue
		}
		if policy.IsAllowlist() && !policy.Trusts(template.EmployeeID) {
			continue
		}
		index = append(index, recognizer.Template{
			EmployeeID:   template.EmployeeID,
			EmployeeNo:   template.EmployeeNo,
			Name:         template.Name,
			Embedding:    template.Embedding,
			ModelVersion: template.ModelVersion,
		})
	}
	verdict := Verdict{Faces: make([]FaceInfo, 0, len(faces))}
	for _, face := range faces {
		info := FaceInfo{BBox: face.Face.BBoxXYXY}
		if face.Embedding == nil {
			info.Status = "unusable"
			verdict.Unusable++
			verdict.Faces = append(verdict.Faces, info)
			continue
		}
		result := recognizer.Match(face.Embedding, index, a.thresholds)
		if result.Status == "known" && result.Similarity >= a.thresholds.Known {
			if eyesRequired && (face.EyesOpen == nil || !*face.EyesOpen) {
				// resting with closed eyes (or an unreadable eye state) is
				// not a present user: it arms the lock like an unknown face
				info.Status = "eyes_closed"
				info.Name = result.Name
				info.Similarity = result.Similarity
				verdict.Unknown++
			} else {
				info.Status = "known"
				info.Name = result.Name
				info.Similarity = result.Similarity
				verdict.Known++
			}
		} else {
			info.Status = "unknown"
			info.Similarity = result.Similarity
			verdict.Unknown++
		}
		verdict.Faces = append(verdict.Faces, info)
	}
	return verdict, nil
}
