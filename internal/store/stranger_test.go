package store

import (
	"context"
	"strings"
	"testing"
)

func TestPromoteStrangerMarksAutoEnrolled(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	track, created, err := store.FindOrCreateStrangerTrack(ctx,
		[]float32{0.2, 0.8, 0.0}, []byte{1, 2, 3}, "image/jpeg", 0.8)
	if err != nil {
		t.Fatalf("creating stranger track: %v", err)
	}
	if !created || track.ID == 0 {
		t.Fatalf("unexpected track: %+v created=%v", track, created)
	}

	employee, err := store.PromoteStranger(ctx, track.ID, "STRANGER-1", "未知-1", "sface:test")
	if err != nil {
		t.Fatalf("promoting stranger: %v", err)
	}
	if !employee.AutoEnrolled {
		t.Fatalf("promoted employee must be marked auto_enrolled: %+v", employee)
	}
	if stored, err := store.GetEmployee(ctx, employee.ID); err != nil || !stored.AutoEnrolled {
		t.Fatalf("auto_enrolled must survive a reload: %+v %v", stored, err)
	}

	// the promoted template carries the live model version, otherwise every
	// version-filtered matcher (recognition and the guard) would ignore it
	templates, err := store.ListTemplates(ctx, employee.ID)
	if err != nil || len(templates) != 1 {
		t.Fatalf("templates: %v %+v", err, templates)
	}
	if templates[0].ModelVersion != "sface:test" {
		t.Fatalf("template model version = %q, want the live engine version", templates[0].ModelVersion)
	}

	// recognition still knows the promoted stranger ...
	matches, err := store.ListMatchTemplates(ctx)
	if err != nil {
		t.Fatalf("listing match templates: %v", err)
	}
	found := false
	for _, template := range matches {
		if template.EmployeeID == employee.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("auto-enrolled employee must stay visible to recognition")
	}

	// ... but the screen guard must not trust an auto-detected stranger
	trusted, err := store.ListGuardTemplates(ctx)
	if err != nil {
		t.Fatalf("listing guard templates: %v", err)
	}
	for _, template := range trusted {
		if template.EmployeeID == employee.ID {
			t.Fatalf("the guard must not trust an auto-enrolled stranger: %+v", template)
		}
	}

	var trackRow struct {
		PromotedID int64
	}
	row := store.db.QueryRowContext(ctx,
		"SELECT COALESCE(promoted_employee_id, 0) FROM stranger_tracks WHERE id = ?", track.ID)
	if err := row.Scan(&trackRow.PromotedID); err != nil {
		t.Fatalf("reading track: %v", err)
	}
	if trackRow.PromotedID != employee.ID {
		t.Fatalf("track must point at the promoted employee")
	}
}

func TestEnsureColumnUpgradesOldDatabases(t *testing.T) {
	store := openTestStore(t)
	// simulate a database created before auto_enrolled existed
	if _, err := store.db.Exec("ALTER TABLE employees DROP COLUMN auto_enrolled"); err != nil {
		t.Skipf("SQLite build cannot drop columns: %v", err)
	}
	if err := store.migrate(); err != nil {
		t.Fatalf("re-running migration: %v", err)
	}
	rows, err := store.db.Query("PRAGMA table_info(employees)")
	if err != nil {
		t.Fatalf("inspecting employees: %v", err)
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal any
			pk         int
		)
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &pk); err != nil {
			t.Fatalf("scanning pragma: %v", err)
		}
		columns[name] = true
	}
	if !columns["auto_enrolled"] {
		t.Fatalf("migration must add the missing auto_enrolled column")
	}
}

func TestAutoEnrolledEmployeeNumberStaysReadable(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	employee, err := store.CreateEmployee(ctx, "E100", "张三", "", true)
	if err != nil {
		t.Fatalf("create employee: %v", err)
	}
	if strings.Contains(employee.EmployeeNo, "STRANGER") || employee.AutoEnrolled {
		t.Fatalf("manual enrollments must not be flagged: %+v", employee)
	}
}
