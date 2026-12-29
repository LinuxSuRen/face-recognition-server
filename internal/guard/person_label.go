package guard

import (
	"context"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// personGalleries holds one learned whole-body appearance gallery per guard
// identity (positive employee / negative platform account). It is loaded from
// the store once per process and updated incrementally, so a body keeps its
// owner's name even when the face is out of view, including across restarts.
type personGalleries struct {
	byID   map[int64]*gallery
	loaded bool
}

func (p *personGalleries) load(ctx context.Context, st *store.Store) error {
	if p.loaded {
		return nil
	}
	p.loaded = true
	if st == nil {
		return nil
	}
	samples, err := st.ListPersonAppearances(ctx)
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
// identity and is ignored; negative ids are valid platform accounts.
func (p *personGalleries) learn(ctx context.Context, st *store.Store, id int64, emb []float32) {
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
		_ = st.AddPersonAppearance(ctx, id, emb)
	}
}

// bestMatch returns the subject whose gallery best matches the embedding at or
// above threshold. Only subjects present in names (the current trust index)
// are considered, so a stranger's body is never labelled with a name.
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

// labelPersons annotates each detected body with the name of the enrolled
// person whose learned appearance matches it, and records new samples from
// face-confirmed bodies. It is display-only: it never changes the lock
// decision. It runs its own re-id pass so the shared ReidSession stays
// untouched; the extra cost is bounded by the number of bodies in frame.
func (a *FaceAnalyzer) labelPersons(ctx context.Context, v *Verdict, img *engine.Image, index []recognizer.Template, settings Settings) {
	if !settings.PersonDetection || !settings.PersonReid {
		return
	}
	if a.reidProvider == nil || !a.reidProvider.PersonReidSupported() || len(v.Persons) == 0 {
		return
	}
	if err := a.galleries.load(ctx, a.store); err != nil {
		return
	}
	names := make(map[int64]string, len(index))
	for _, t := range index {
		names[t.EmployeeID] = t.Name
	}
	// Embed each body once and reuse the result for both learning and
	// labelling, so a body is never passed through the model twice in a frame.
	embeds := make([][]float32, len(v.Persons))
	for i := range v.Persons {
		emb, err := a.reidProvider.EmbedPerson(img, v.Persons[i])
		if err != nil || !validAppearance(emb) {
			continue
		}
		embeds[i] = emb
	}
	// Learn from a face-confirmed body: a known face inside exactly one body.
	for fi, face := range v.Faces {
		if face.EmployeeID == 0 {
			continue
		}
		pi := associatedPerson(v.Faces, fi, v.Persons)
		if pi < 0 || embeds[pi] == nil {
			continue
		}
		a.galleries.learn(ctx, a.store, face.EmployeeID, embeds[pi])
	}
	// Label each body by its best gallery match.
	for i := range v.Persons {
		if embeds[i] == nil {
			continue
		}
		if _, name := a.galleries.bestMatch(embeds[i], names, settings.ReidThreshold); name != "" {
			v.Persons[i].Name = name
		}
	}
}
