package store

import (
	"context"
	"math"
)

// maxPersonAppearancesPerSubject bounds the persisted whole-body appearance
// gallery per guard identity, matching the in-memory gallery kept by the
// guard. The newest samples win; older ones are evicted.
const maxPersonAppearancesPerSubject = 24

// AddPersonAppearance persists one whole-body appearance sample for a guard
// subject. The subject id is the guard identity space: positive for employees,
// negative for platform accounts. Only the newest samples per subject are kept.
func (s *Store) AddPersonAppearance(ctx context.Context, subjectID int64, embedding []float32) error {
	for _, value := range embedding {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return ErrInvalidEmbedding
		}
	}
	if len(embedding) == 0 {
		return ErrInvalidEmbedding
	}
	blob := make([]byte, len(embedding)*4)
	for i, value := range embedding {
		bits := math.Float32bits(value)
		blob[i*4] = byte(bits)
		blob[i*4+1] = byte(bits >> 8)
		blob[i*4+2] = byte(bits >> 16)
		blob[i*4+3] = byte(bits >> 24)
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO person_appearances (subject_id, embedding, embedding_dim, created_at)
		VALUES (?, ?, ?, ?)`,
		subjectID, blob, len(embedding), utcNow()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM person_appearances
		WHERE subject_id = ? AND id NOT IN (
			SELECT id FROM person_appearances WHERE subject_id = ? ORDER BY id DESC LIMIT ?
		)`, subjectID, subjectID, maxPersonAppearancesPerSubject)
	return err
}

// ListPersonAppearances loads every persisted appearance sample grouped by
// guard subject id. Stale rows for subjects that no longer exist are simply
// ignored by the caller; they are bounded per subject and harmless.
func (s *Store) ListPersonAppearances(ctx context.Context) (map[int64][][]float32, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT subject_id, embedding, embedding_dim FROM person_appearances ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[int64][][]float32{}
	for rows.Next() {
		var subjectID int64
		var blob []byte
		var dim int
		if err := rows.Scan(&subjectID, &blob, &dim); err != nil {
			return nil, err
		}
		if dim == 0 || len(blob)/4 != dim {
			continue
		}
		result[subjectID] = append(result[subjectID], decodeFloat32(blob))
	}
	return result, rows.Err()
}
