package store

import (
	"context"
	"database/sql"
	"errors"
)

// maxGuardEvents bounds the audit trail: the screen guard stores a frame
// snapshot per event, so the table must never grow without limit.
const maxGuardEvents = 200

// GuardEvent is one auditable screen guard occurrence.
type GuardEvent struct {
	ID             int64   `json:"id"`
	Kind           string  `json:"kind"`   // lock | lock_failed
	Reason         string  `json:"reason"` // unknown_face | manual_test
	KnownCount     int     `json:"known_count"`
	UnknownCount   int     `json:"unknown_count"`
	BestSimilarity float64 `json:"best_similarity"`
	HasImage       bool    `json:"has_image"`
	ImageMimeType  string  `json:"image_mime_type"`
	CreatedAt      string  `json:"created_at"`
}

// GuardEventInput is what the guard hands to the store.
type GuardEventInput struct {
	Kind           string
	Reason         string
	KnownCount     int
	UnknownCount   int
	BestSimilarity float64
	Image          []byte
	ImageMimeType  string
}

// CreateGuardEvent stores one event and prunes the oldest rows so the audit
// trail (and its snapshots) stay bounded.
func (s *Store) CreateGuardEvent(ctx context.Context, input GuardEventInput) (*GuardEvent, error) {
	var imageValue any
	if len(input.Image) > 0 {
		imageValue = input.Image
	}
	var mimeValue any
	if input.ImageMimeType != "" {
		mimeValue = input.ImageMimeType
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO guard_events
		    (kind, reason, known_count, unknown_count, best_similarity,
		     image, image_mime_type, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		input.Kind, input.Reason, input.KnownCount, input.UnknownCount,
		input.BestSimilarity, imageValue, mimeValue, utcNow())
	if err != nil {
		return nil, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return nil, err
	}
	_, _ = s.db.ExecContext(ctx, `
		DELETE FROM guard_events
		WHERE id NOT IN (SELECT id FROM guard_events ORDER BY id DESC LIMIT ?)`,
		maxGuardEvents)
	return s.GetGuardEvent(ctx, id)
}

// ListGuardEvents returns one page of events, newest first.
func (s *Store) ListGuardEvents(ctx context.Context, page, pageSize int) ([]GuardEvent, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM guard_events").Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, kind, reason, known_count, unknown_count, best_similarity,
		       image IS NOT NULL, COALESCE(image_mime_type, ''), created_at
		FROM guard_events
		ORDER BY id DESC
		LIMIT ? OFFSET ?`, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	events := []GuardEvent{}
	for rows.Next() {
		var event GuardEvent
		if err := rows.Scan(&event.ID, &event.Kind, &event.Reason,
			&event.KnownCount, &event.UnknownCount, &event.BestSimilarity,
			&event.HasImage, &event.ImageMimeType, &event.CreatedAt); err != nil {
			return nil, 0, err
		}
		events = append(events, event)
	}
	return events, total, rows.Err()
}

// GetGuardEvent returns one event.
func (s *Store) GetGuardEvent(ctx context.Context, id int64) (*GuardEvent, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, kind, reason, known_count, unknown_count, best_similarity,
		       image IS NOT NULL, COALESCE(image_mime_type, ''), created_at
		FROM guard_events WHERE id = ?`, id)
	var event GuardEvent
	err := row.Scan(&event.ID, &event.Kind, &event.Reason,
		&event.KnownCount, &event.UnknownCount, &event.BestSimilarity,
		&event.HasImage, &event.ImageMimeType, &event.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &event, nil
}

// GetGuardEventImage returns the stored frame snapshot of one event.
func (s *Store) GetGuardEventImage(ctx context.Context, id int64) ([]byte, string, error) {
	row := s.db.QueryRowContext(ctx,
		"SELECT image, COALESCE(image_mime_type, 'image/jpeg') FROM guard_events WHERE id = ?", id)
	var image []byte
	var mimeType string
	err := row.Scan(&image, &mimeType)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && image == nil) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	return image, mimeType, nil
}

// ListGuardTemplates returns every embedding the screen guard must trust:
// enabled employees of the face library plus enabled platform accounts that
// bound a face under "我的人脸".
//
// EmployeeID stays positive for employees and turns negative for platform
// accounts, so the recognizer's per-id grouping never merges the two id
// spaces (whose values would otherwise collide).
func (s *Store) ListGuardTemplates(ctx context.Context) ([]MatchTemplate, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.employee_id, t.embedding, t.model_version, e.employee_no, e.name
		FROM face_templates t
		JOIN employees e ON e.id = t.employee_id
		WHERE e.enabled = 1 AND t.embedding_dim > 0 AND e.auto_enrolled = 0
		UNION ALL
		SELECT f.id, -f.user_id, f.embedding, f.model_version,
		       'user:' || u.username,
		       COALESCE(NULLIF(u.display_name, ''), u.username)
		FROM user_faces f
		JOIN users u ON u.id = f.user_id
		WHERE u.enabled = 1 AND f.embedding_dim > 0
		AND NOT EXISTS (SELECT 1 FROM account_employees b WHERE b.user_id=u.id)
		ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var templates []MatchTemplate
	for rows.Next() {
		var item MatchTemplate
		var blob []byte
		if err := rows.Scan(&item.TemplateID, &item.EmployeeID, &blob,
			&item.ModelVersion, &item.EmployeeNo, &item.Name); err != nil {
			return nil, err
		}
		item.Embedding = decodeFloat32(blob)
		templates = append(templates, item)
	}
	return templates, rows.Err()
}
