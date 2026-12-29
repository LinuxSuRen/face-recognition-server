package guard

import (
	"context"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// personGalleries holds one learned whole-body appearance gallery per identity
// within a namespace (scope). It is loaded from the store once and updated
// incrementally, so a body keeps its name even when the face is out of view,
// including across restarts.
type personGalleries struct {
	byID   map[int64]*gallery
	loaded bool
}

func (p *personGalleries) load(ctx context.Context, st *store.Store, scope string) error {
	if p.loaded {
		return nil
	}
	p.loaded = true
	if st == nil {
		return nil
	}
	samples, err := st.ListPersonAppearances(ctx, scope)
	if err != nil {
		p.loaded = false
		return err
	}
	p.byID = make(map[int64]*gallery, len(samples))
	for id, embeddings := range samples {
		g := &gallery{}
		for _, emb := range embeddings {
			g.add(emb)
		}
		p.byID[id] = g
	}
	return nil
}

// learn records one appearance sample for a subject, de-duplicating near
// duplicates in memory and persisting the new sample. id == 0 means no
// identity and is ignored.
func (p *personGalleries) learn(ctx context.Context, st *store.Store, scope string, id int64, emb []float32) {
	if id == 0 || !validAppearance(emb) {
		return
	}
	if p.byID == nil {
		p.byID = map[int64]*gallery{}
	}
	g := p.byID[id]
	if g == nil {
		g = &gallery{}
		p.byID[id] = g
	}
	if g.best(emb) >= 0.98 {
		return
	}
	g.add(emb)
	if st != nil {
		_ = st.AddPersonAppearance(ctx, scope, id, emb)
	}
}

// bestMatch returns the subject whose gallery best matches the embedding at or
// above threshold. Only subjects present in names are considered, so a
// stranger's body is never labelled with a name.
func (p *personGalleries) bestMatch(emb []float32, names map[int64]string, threshold float64) (int64, string) {
	var bestID int64
	best := -1.0
	for id, g := range p.byID {
		if _, ok := names[id]; !ok {
			continue
		}
		if score := g.best(emb); score > best {
			best = score
			bestID = id
		}
	}
	if best < threshold {
		return 0, ""
	}
	return bestID, names[bestID]
}

// BodyLabeler learns and applies whole-body appearance galleries in one
// identity namespace. It is shared by the local guard (scope "guard": positive
// employee / negative account) and the fleet device guard (scope "fleet":
// positive account / negative employee), which use different sign conventions.
type BodyLabeler struct {
	scope     string
	galleries personGalleries
}

// NewBodyLabeler returns a labeler for one identity scope.
func NewBodyLabeler(scope string) *BodyLabeler {
	return &BodyLabeler{scope: scope}
}

// LabelFace is one known face that may teach a body appearance.
type LabelFace struct {
	ID   int64      // identity in the caller's namespace
	BBox [4]float32 // face box in image coordinates
}

// Label embeds every body once, records appearance samples for face-confirmed
// bodies and annotates each body with the best-matching name. It is
// display-only and never changes the lock decision.
func (l *BodyLabeler) Label(ctx context.Context, st *store.Store, provider engine.PersonReidProvider, img *engine.Image, knownFaces []LabelFace, persons []engine.PersonBox, names map[int64]string, threshold float64) {
	if provider == nil || !provider.PersonReidSupported() || len(persons) == 0 {
		return
	}
	if err := l.galleries.load(ctx, st, l.scope); err != nil {
		return
	}
	// Embed each body once and reuse the result for both learning and
	// labelling, so a body is never passed through the model twice in a frame.
	embeds := make([][]float32, len(persons))
	for i := range persons {
		emb, err := provider.EmbedPerson(img, persons[i])
		if err != nil || !validAppearance(emb) {
			continue
		}
		embeds[i] = emb
	}
	// Learn from a face-confirmed body: a known face inside exactly one body.
	boxes := make([][4]float32, len(knownFaces))
	for i := range knownFaces {
		boxes[i] = knownFaces[i].BBox
	}
	for fi, face := range knownFaces {
		if face.ID == 0 {
			continue
		}
		pi := associatedPersonBoxes(boxes, fi, persons)
		if pi < 0 || embeds[pi] == nil {
			continue
		}
		l.galleries.learn(ctx, st, l.scope, face.ID, embeds[pi])
	}
	// Label each body by its best gallery match.
	for i := range persons {
		if embeds[i] == nil {
			continue
		}
		if _, name := l.galleries.bestMatch(embeds[i], names, threshold); name != "" {
			persons[i].Name = name
		}
	}
}

// labelPersons annotates each detected body with the name of the enrolled
// person whose learned appearance matches it. It is display-only: it never
// changes the lock decision.
func (a *FaceAnalyzer) labelPersons(ctx context.Context, v *Verdict, img *engine.Image, index []recognizer.Template, settings Settings) {
	if !settings.PersonDetection || !settings.PersonReid || len(v.Persons) == 0 {
		return
	}
	if a.labeler == nil {
		a.labeler = NewBodyLabeler("guard")
	}
	names := make(map[int64]string, len(index))
	for _, t := range index {
		names[t.EmployeeID] = t.Name
	}
	faces := make([]LabelFace, 0, len(v.Faces))
	for _, face := range v.Faces {
		if face.EmployeeID == 0 {
			continue
		}
		faces = append(faces, LabelFace{ID: face.EmployeeID, BBox: face.BBox})
	}
	a.labeler.Label(ctx, a.store, a.reidProvider, img, faces, v.Persons, names, settings.ReidThreshold)
}
