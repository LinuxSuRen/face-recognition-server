package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// BoundEmployee intentionally excludes photos and embeddings.
type BoundEmployee struct {
	ID          int64  `json:"id"`
	EmployeeNo  string `json:"employee_no"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	SampleCount int    `json:"sample_count"`
}

var ErrBindingConflict = errors.New("employee unavailable for login")
var ErrBoundFace = errors.New("face managed by employee binding")

const loginSampleCount = `(SELECT count(*) FROM face_templates t WHERE t.employee_id=e.id AND t.embedding_dim>0)`
const employeeSummary = `SELECT e.id,e.employee_no,e.name,e.enabled,` + loginSampleCount + ` FROM employees e `
const eligible = `e.enabled=1 AND e.auto_enrolled=0 AND EXISTS (SELECT 1 FROM face_templates t WHERE t.employee_id=e.id AND t.embedding_dim>0)`

func (s *Store) BoundEmployee(ctx context.Context, userID int64) (*BoundEmployee, error) {
	var e BoundEmployee
	err := s.db.QueryRowContext(ctx, employeeSummary+` JOIN account_employees b ON e.id=b.employee_id WHERE b.user_id=?`, userID).Scan(&e.ID, &e.EmployeeNo, &e.Name, &e.Enabled, &e.SampleCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &e, err
}

func (s *Store) EligibleEmployees(ctx context.Context, q string) ([]BoundEmployee, error) {
	q = strings.TrimSpace(q)
	rows, err := s.db.QueryContext(ctx, employeeSummary+` WHERE `+eligible+`
 AND NOT EXISTS (SELECT 1 FROM account_employees b WHERE b.employee_id=e.id)
 AND (instr(lower(e.name),lower(?))>0 OR instr(lower(e.employee_no),lower(?))>0)
 ORDER BY e.employee_no,e.id LIMIT 50`, q, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []BoundEmployee{}
	for rows.Next() {
		var e BoundEmployee
		if err := rows.Scan(&e.ID, &e.EmployeeNo, &e.Name, &e.Enabled, &e.SampleCount); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}

// SetBoundEmployee rechecks eligibility and exclusivity in the write itself.
// A failed replacement can never drop the account's previous binding.
func (s *Store) SetBoundEmployee(ctx context.Context, userID int64, employeeID *int64) error {
	if _, err := s.GetUser(ctx, userID); err != nil {
		return err
	}
	if employeeID == nil {
		_, err := s.db.ExecContext(ctx, `DELETE FROM account_employees WHERE user_id=?`, userID)
		return err
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO account_employees(user_id,employee_id)
 SELECT ?,e.id FROM employees e WHERE e.id=? AND `+eligible+`
 AND NOT EXISTS (SELECT 1 FROM account_employees b WHERE b.employee_id=e.id AND b.user_id<>?)
 ON CONFLICT(user_id) DO UPDATE SET employee_id=excluded.employee_id`, userID, *employeeID, userID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrBindingConflict
	}
	return err
}

// Once an employee is a login credential, ordinary employee editors and
// ingestion tokens must not be able to change it. Check inside each write.
type bindingAdminKey struct{}

func WithBindingAdmin(ctx context.Context) context.Context {
	return context.WithValue(ctx, bindingAdminKey{}, true)
}
func IsBindingAdmin(ctx context.Context) bool { return ctx.Value(bindingAdminKey{}) == true }

const editableEmployee = ` AND (? OR NOT EXISTS (SELECT 1 FROM account_employees WHERE employee_id=?))`

// A personal sample is dormant while linked, including when the employee is
// disabled or has no usable samples. Only an unlink restores the personal set.
const loginFaces = `SELECT f.id,f.user_id,0 AS employee_id,f.embedding,f.embedding_dim,f.model_version
 FROM user_faces f JOIN users u ON u.id=f.user_id WHERE u.enabled=1
 AND NOT EXISTS (SELECT 1 FROM account_employees b WHERE b.user_id=u.id)
 UNION ALL
 SELECT t.id,b.user_id,b.employee_id,t.embedding,t.embedding_dim,t.model_version
 FROM account_employees b JOIN users u ON u.id=b.user_id JOIN employees e ON e.id=b.employee_id
 JOIN face_templates t ON t.employee_id=e.id
 WHERE u.enabled=1 AND e.enabled=1 AND e.auto_enrolled=0 AND t.embedding_dim>0`

// CreateFaceSession checks that the matched sample still belongs to this
// enabled account at the moment the session is issued (including after rebind).
func (s *Store) CreateFaceSession(ctx context.Context, hash string, face UserFace, lifetime time.Duration) error {
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339)
	res, err := s.db.ExecContext(ctx, `INSERT INTO sessions(token_hash,user_id,created_at,last_seen_at,expires_at)
 SELECT ?,user_id,?,?,? FROM (`+loginFaces+`) WHERE user_id=? AND employee_id=? AND id=?`, hash, stamp, stamp, now.Add(lifetime).Format(time.RFC3339), face.UserID, face.EmployeeID, face.ID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}
