package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var (
	ErrDeviceNotFound = errors.New("device not found")
	ErrDeviceToken    = errors.New("invalid or expired device token")
	ErrDevicePolicy   = errors.New("invalid device policy")
)

// DevicePolicy stores only additional trusted accounts and employees. The
// owner is implicit. TrustedUserIDs are platform accounts; TrustedEmployeeIDs
// are face-library employees and may only be set by an administrator.
type DevicePolicy struct {
	Enabled            bool    `json:"enabled"`
	CameraID           string  `json:"camera_id"`
	Trigger            string  `json:"trigger"`
	LockAfterSeconds   int     `json:"lock_after_seconds"`
	CooldownSeconds    int     `json:"cooldown_seconds"`
	FPS                int     `json:"fps"`
	WakeOnTrusted      bool    `json:"wake_on_trusted"`
	TrustedUserIDs     []int64 `json:"trusted_user_ids"`
	TrustedEmployeeIDs []int64 `json:"trusted_employee_ids"`
	// The three fields below default to an enabled in-frame session
	// (person detection, ReID and similarity 0.5) when a stored policy
	// predates them. Pointers keep an explicit false distinguishable.
	PersonDetection *bool    `json:"person_detection,omitempty"`
	PersonReid      *bool    `json:"person_reid,omitempty"`
	ReidThreshold   *float64 `json:"reid_threshold,omitempty"`
}

// PersonDetectionEnabled reports whether whole-body detection is on. Older
// policies without the field default to on.
func (p DevicePolicy) PersonDetectionEnabled() bool {
	return p.PersonDetection == nil || *p.PersonDetection
}

// PersonReidEnabled reports whether appearance consistency is on. Older
// policies without the field default to on.
func (p DevicePolicy) PersonReidEnabled() bool {
	return p.PersonReid == nil || *p.PersonReid
}

// EffectiveReidThreshold returns the configured appearance threshold, or the
// guard's default before the policy included it.
func (p DevicePolicy) EffectiveReidThreshold() float64 {
	if p.ReidThreshold == nil || *p.ReidThreshold <= 0 || *p.ReidThreshold > 1 {
		return 0.5
	}
	return *p.ReidThreshold
}

type Device struct {
	ID        int64        `json:"id"`
	OwnerID   int64        `json:"owner_id"`
	OwnerName string       `json:"owner_name"`
	Name      string       `json:"name"`
	Platform  string       `json:"platform"`
	Serial    string       `json:"-"`
	Policy    DevicePolicy `json:"policy"`
	Revoked   bool         `json:"revoked"`
}

// DeviceCandidate exposes only the identity fields needed by the trust picker.
type DeviceCandidate struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	// Kind is "account" for a platform account or "employee" for a
	// face-library employee, so the UI can split the selection on save.
	Kind string `json:"kind"`
}

// DeviceDecision records the lock rule and timing, never the observed faces.
type DeviceDecision struct {
	Trigger          string `json:"trigger,omitempty"`
	Reason           string `json:"reason,omitempty"`
	ElapsedMS        int64  `json:"elapsed_ms,omitempty"`
	LockAfterSeconds int    `json:"lock_after_seconds,omitempty"`
	// ReidReason explains why the trusted-person session did or did not
	// maintain trust when the lock was requested.
	ReidReason string `json:"reid_reason,omitempty"`
}

type DeviceEvent struct {
	ID        int64  `json:"id"`
	DeviceID  int64  `json:"device_id"`
	Kind      string `json:"kind"`
	CreatedAt string `json:"created_at"`
	DeviceDecision
}

// CreateDeviceToken stores only the digest of a short-lived registration token.
func (s *Store) CreateDeviceToken(ctx context.Context, ownerID int64, hash string, expires time.Time) error {
	if hash == "" {
		return ErrDeviceToken
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM device_tokens WHERE expires_ms <= ?`, time.Now().UnixMilli()); err != nil {
		return err
	}
	var id int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO device_tokens (token_hash, owner_id, expires_ms)
		SELECT ?, id, ? FROM users WHERE id=? AND enabled=1 RETURNING owner_id`,
		hash, expires.UnixMilli(), ownerID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDevicePolicy
	}
	return err
}

// RegisterDevice claims the token and binds a certificate in one transaction.
func (s *Store) RegisterDevice(ctx context.Context, hash, name, platform, serial string) (Device, error) {
	if strings.TrimSpace(serial) == "" || strings.TrimSpace(name) == "" {
		return Device{}, ErrDevicePolicy
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Device{}, err
	}
	defer tx.Rollback()
	// Write first so competing registrations serialize even across connections.
	var ownerID, expires int64
	err = tx.QueryRowContext(ctx, `
		DELETE FROM device_tokens WHERE token_hash=?
		AND EXISTS (SELECT 1 FROM users WHERE id=device_tokens.owner_id AND enabled=1)
		RETURNING owner_id, expires_ms`, hash).Scan(&ownerID, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrDeviceToken
	}
	if err != nil {
		return Device{}, err
	}
	if expires <= time.Now().UnixMilli() {
		return Device{}, ErrDeviceToken
	}
	policy, err := json.Marshal(DevicePolicy{
		Trigger: "no_known_face", LockAfterSeconds: 3, CooldownSeconds: 30,
		FPS: 1, TrustedUserIDs: []int64{},
	})
	if err != nil {
		return Device{}, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO devices (owner_id, name, platform, serial, policy)
		VALUES (?, ?, ?, ?, ?) RETURNING id`, ownerID, name, platform, serial, string(policy)).Scan(&id)
	if err != nil {
		return Device{}, err
	}
	d, err := scanDevice(tx.QueryRowContext(ctx, deviceSelect+` WHERE d.id=?`, id))
	if err != nil {
		return Device{}, err
	}
	if err := commitDeviceEvent(ctx, tx, id, "registered", DeviceDecision{}); err != nil {
		return Device{}, err
	}
	return d, nil
}

const deviceSelect = `
	SELECT d.id, d.owner_id, u.username, d.name, d.platform, d.serial, d.policy, d.revoked
	FROM devices d JOIN users u ON u.id=d.owner_id`

func scanDevice(row interface{ Scan(...any) error }) (Device, error) {
	var d Device
	var policy string
	err := row.Scan(&d.ID, &d.OwnerID, &d.OwnerName, &d.Name, &d.Platform, &d.Serial, &policy, &d.Revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrDeviceNotFound
	}
	if err != nil {
		return Device{}, err
	}
	if err := json.Unmarshal([]byte(policy), &d.Policy); err != nil {
		return Device{}, err
	}
	return d, nil
}

// DeviceBySerial only authenticates active devices with enabled owners.
func (s *Store) DeviceBySerial(ctx context.Context, serial string) (Device, error) {
	return scanDevice(s.db.QueryRowContext(ctx, deviceSelect+` WHERE d.serial=? AND d.revoked=0 AND u.enabled=1`, serial))
}

// GetDevice includes revoked devices for audit, not authentication.
func (s *Store) GetDevice(ctx context.Context, id int64) (Device, error) {
	return scanDevice(s.db.QueryRowContext(ctx, deviceSelect+` WHERE d.id=?`, id))
}

// ListDevices returns non-revoked devices for one owner or, for zero, all owners.
func (s *Store) ListDevices(ctx context.Context, ownerID int64) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx, deviceSelect+` WHERE d.revoked=0 AND (?=0 OR d.owner_id=?) ORDER BY d.id DESC`, ownerID, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	devices := []Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		devices = append(devices, d)
	}
	return devices, rows.Err()
}

// DeviceCandidates returns one search page and the entire selection in policy
// order. accountsOnly restricts the search to platform accounts (device
// owners); administrators additionally include face-library employees.
func (s *Store) DeviceCandidates(ctx context.Context, d Device, q string, page, pageSize int, accountsOnly bool) (data, selected []DeviceCandidate, total int, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, 0, err
	}
	defer tx.Rollback()
	q = strings.TrimSpace(q)
	// One numbered owner arg (?1) for the account branch; the employee branch
	// takes none. The search predicate binds q at ?2 and ?3.
	source := `(
		SELECT 'account' AS kind, u.id AS id, u.username AS username,
		       COALESCE(u.display_name,'') AS display_name
		FROM users u WHERE u.enabled=1 AND u.id<>?1`
	if !accountsOnly {
		source += `
		UNION ALL
		SELECT 'employee' AS kind, e.id AS id, e.employee_no AS username,
		       e.name AS display_name
		FROM employees e
		WHERE e.enabled=1 AND e.auto_enrolled=0 AND EXISTS (
			SELECT 1 FROM face_templates t WHERE t.employee_id=e.id AND t.embedding_dim>0)
		  AND NOT EXISTS (SELECT 1 FROM account_employees b WHERE b.employee_id=e.id)`
	}
	source += `)`
	filter := ` WHERE (?2='' OR instr(lower(username),lower(?2))>0 OR instr(lower(display_name),lower(?2))>0)`
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+source+filter, d.OwnerID, q).Scan(&total); err != nil {
		return nil, nil, 0, err
	}
	data = []DeviceCandidate{}
	if page > 0 && pageSize > 0 && total > 0 && page-1 <= (total-1)/pageSize {
		data, err = queryDeviceCandidates(ctx, tx, `SELECT id, username, display_name, kind FROM `+source+filter+`
			ORDER BY username COLLATE NOCASE, id LIMIT ? OFFSET ?`, d.OwnerID, q, pageSize, (page-1)*pageSize)
		if err != nil {
			return nil, nil, 0, err
		}
	}
	selected = []DeviceCandidate{}
	if len(d.Policy.TrustedUserIDs) > 0 {
		ids, err := json.Marshal(d.Policy.TrustedUserIDs)
		if err != nil {
			return nil, nil, 0, err
		}
		accounts, err := queryDeviceCandidates(ctx, tx, `
			SELECT j.value, coalesce(u.username,''), coalesce(u.display_name,''), 'account'
			FROM json_each(?) j LEFT JOIN users u ON u.id=j.value AND u.enabled=1
			ORDER BY j.key`, string(ids))
		if err != nil {
			return nil, nil, 0, err
		}
		selected = append(selected, accounts...)
	}
	if len(d.Policy.TrustedEmployeeIDs) > 0 {
		ids, err := json.Marshal(d.Policy.TrustedEmployeeIDs)
		if err != nil {
			return nil, nil, 0, err
		}
		employees, err := queryDeviceCandidates(ctx, tx, `
			SELECT j.value, coalesce(e.employee_no,''), coalesce(e.name,''), 'employee'
			FROM json_each(?) j LEFT JOIN employees e ON e.id=j.value AND e.enabled=1
			ORDER BY j.key`, string(ids))
		if err != nil {
			return nil, nil, 0, err
		}
		selected = append(selected, employees...)
	}
	return data, selected, total, tx.Commit()
}

func queryDeviceCandidates(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]DeviceCandidate, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeviceCandidate{}
	for rows.Next() {
		var c DeviceCandidate
		if err := rows.Scan(&c.ID, &c.Username, &c.DisplayName, &c.Kind); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UserDisplayNames resolves id → display name for the given accounts, so the
// fleet analysis can show an administrator concrete names without carrying a
// full directory membership.
func (s *Store) UserDisplayNames(ctx context.Context, ids []int64) (map[int64]string, error) {
	result := map[int64]string{}
	if len(ids) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(ids))
	placeholders := make([]string, 0, len(ids))
	for _, id := range ids {
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(NULLIF(display_name,''), username) FROM users
		WHERE id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		result[id] = name
	}
	return result, rows.Err()
}

// SaveDevicePolicy replaces the complete policy, checking trust in the same
// transaction as the change so that concurrent revocation cannot be undone.
func (s *Store) SaveDevicePolicy(ctx context.Context, id int64, p DevicePolicy) error {
	switch p.Trigger {
	case "unknown_face", "no_known_face", "no_face":
	default:
		return ErrDevicePolicy
	}
	if (p.Enabled && strings.TrimSpace(p.CameraID) == "") ||
		p.LockAfterSeconds < 1 || p.LockAfterSeconds > 60 ||
		p.CooldownSeconds < 5 || p.CooldownSeconds > 3600 ||
		p.FPS < 1 || p.FPS > 5 || len(p.TrustedUserIDs)+len(p.TrustedEmployeeIDs) > 32 ||
		(p.ReidThreshold != nil && (*p.ReidThreshold <= 0 || *p.ReidThreshold > 1)) {
		return ErrDevicePolicy
	}
	if p.TrustedUserIDs == nil {
		p.TrustedUserIDs = []int64{}
	}
	if p.TrustedEmployeeIDs == nil {
		p.TrustedEmployeeIDs = []int64{}
	}
	policy, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ownerID int64
	err = tx.QueryRowContext(ctx, `UPDATE devices SET policy=? WHERE id=? AND revoked=0 RETURNING owner_id`, string(policy), id).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeviceNotFound
	}
	if err != nil {
		return err
	}
	// IN counts each enabled account just once, including the implicit owner.
	var count int
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM users WHERE enabled=1 AND
		(id=? OR id IN (SELECT value FROM json_each(?, '$.trusted_user_ids')))`,
		ownerID, string(policy)).Scan(&count)
	if err != nil {
		return err
	}
	if count != 1+len(p.TrustedUserIDs) {
		return ErrDevicePolicy
	}
	// Employees must still exist, be enabled, be unbound and carry templates.
	var empCount int
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM employees e
		WHERE e.enabled=1 AND e.auto_enrolled=0 AND
		      e.id IN (SELECT value FROM json_each(?, '$.trusted_employee_ids')) AND
		      EXISTS (SELECT 1 FROM face_templates t WHERE t.employee_id=e.id AND t.embedding_dim>0) AND
		      NOT EXISTS (SELECT 1 FROM account_employees b WHERE b.employee_id=e.id)`,
		string(policy)).Scan(&empCount)
	if err != nil {
		return err
	}
	if empCount != len(p.TrustedEmployeeIDs) {
		return ErrDevicePolicy
	}
	return commitDeviceEvent(ctx, tx, id, "policy", DeviceDecision{})
}

// RevokeDevice permanently retires the serial, retaining the event history.
func (s *Store) RevokeDevice(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `UPDATE devices SET revoked=1 WHERE id=? AND revoked=0 RETURNING id`, id).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeviceNotFound
	}
	if err != nil {
		return err
	}
	return commitDeviceEvent(ctx, tx, id, "revoked", DeviceDecision{})
}

func (s *Store) AddDeviceEvent(ctx context.Context, id int64, kind string) error {
	return s.AddDeviceDecision(ctx, id, kind, DeviceDecision{})
}

func (s *Store) AddDeviceDecision(ctx context.Context, id int64, kind string, decision DeviceDecision) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return commitDeviceEvent(ctx, tx, id, kind, decision)
}

// commitDeviceEvent commits the audited mutation and retention together.
func commitDeviceEvent(ctx context.Context, tx *sql.Tx, id int64, kind string, decision DeviceDecision) error {
	err := tx.QueryRowContext(ctx, `
		INSERT INTO device_events (device_id, kind, created_at, trigger, reason, elapsed_ms, lock_after_seconds)
		SELECT id, ?, ?, ?, ?, ?, ? FROM devices WHERE id=? RETURNING device_id`, kind, utcNow(),
		decision.Trigger, decision.Reason, decision.ElapsedMS, decision.LockAfterSeconds, id).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeviceNotFound
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		DELETE FROM device_events WHERE device_id=? AND id <
		(SELECT id FROM device_events WHERE device_id=? ORDER BY id DESC LIMIT 1 OFFSET 199)`, id, id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// DeviceEvents lists the newest 200 audit entries in reverse insertion order.
func (s *Store) DeviceEvents(ctx context.Context, id int64) ([]DeviceEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, device_id, kind, created_at, trigger, reason, elapsed_ms, lock_after_seconds
		FROM device_events WHERE device_id=? ORDER BY id DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []DeviceEvent{}
	for rows.Next() {
		var e DeviceEvent
		if err := rows.Scan(&e.ID, &e.DeviceID, &e.Kind, &e.CreatedAt, &e.Trigger, &e.Reason, &e.ElapsedMS, &e.LockAfterSeconds); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}
