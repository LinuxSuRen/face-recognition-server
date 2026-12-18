package store

import (
	"context"
	"testing"
)

func TestGuardEventLifecycleAndPruning(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	created, err := store.CreateGuardEvent(ctx, GuardEventInput{
		Kind:           "lock",
		Reason:         "unknown_face",
		KnownCount:     0,
		UnknownCount:   2,
		BestSimilarity: 0.31,
		Image:          []byte("frame-bytes"),
		ImageMimeType:  "image/jpeg",
	})
	if err != nil {
		t.Fatalf("create guard event: %v", err)
	}
	if created.ID == 0 || !created.HasImage || created.CreatedAt == "" {
		t.Fatalf("unexpected row: %+v", created)
	}

	events, total, err := store.ListGuardEvents(ctx, 1, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if total != 1 || len(events) != 1 || events[0].Kind != "lock" {
		t.Fatalf("unexpected page: total=%d %+v", total, events)
	}
	image, mimeType, err := store.GetGuardEventImage(ctx, created.ID)
	if err != nil || string(image) != "frame-bytes" || mimeType != "image/jpeg" {
		t.Fatalf("image: %v %q %q", err, image, mimeType)
	}
	if _, _, err := store.GetGuardEventImage(ctx, created.ID+1000); err != ErrNotFound {
		t.Fatalf("missing image must be ErrNotFound, got %v", err)
	}

	// the audit trail is bounded: the oldest rows disappear
	for index := 0; index < maxGuardEvents+10; index++ {
		if _, err := store.CreateGuardEvent(ctx, GuardEventInput{
			Kind: "lock_failed", Reason: "unknown_face",
		}); err != nil {
			t.Fatalf("create extra event: %v", err)
		}
	}
	_, total, err = store.ListGuardEvents(ctx, 1, 1)
	if err != nil {
		t.Fatalf("list after pruning: %v", err)
	}
	if total != maxGuardEvents {
		t.Fatalf("events = %d, want the %d cap", total, maxGuardEvents)
	}
}

func TestListGuardTemplatesTrustsEmployeesAndAccounts(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	employee, err := store.CreateEmployee(ctx, "E001", "张三", "", true)
	if err != nil {
		t.Fatalf("create employee: %v", err)
	}
	if _, err := store.AddTemplate(ctx, employee.ID, Enrollment{
		Embedding: []float32{0.1, 0.9, 0.0}, ModelVersion: "sface:test",
		Image: []byte{1, 2, 3}, ImageMimeType: "image/jpeg",
	}); err != nil {
		t.Fatalf("add template: %v", err)
	}
	disabled, err := store.CreateEmployee(ctx, "E002", "离职", "", false)
	if err != nil {
		t.Fatalf("create disabled employee: %v", err)
	}
	if _, err := store.AddTemplate(ctx, disabled.ID, Enrollment{
		Embedding: []float32{1, 0, 0}, ModelVersion: "sface:test",
		Image: []byte{1, 2, 3}, ImageMimeType: "image/jpeg",
	}); err != nil {
		t.Fatalf("add disabled template: %v", err)
	}

	user, err := store.CreateUser(ctx, "alice", "Alice", "hash", "user", true)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if _, err := store.AddUserFace(ctx, user.ID, UserFaceEnrollment{
		Embedding: []float32{0.0, 0.0, 1.0}, ModelVersion: "sface:test",
		Image: []byte{1, 2, 3}, ImageMimeType: "image/jpeg",
	}); err != nil {
		t.Fatalf("add user face: %v", err)
	}

	templates, err := store.ListGuardTemplates(ctx)
	if err != nil {
		t.Fatalf("list guard templates: %v", err)
	}
	if len(templates) != 2 {
		t.Fatalf("templates = %d, want 2 (one employee + one account)", len(templates))
	}
	seenUser := false
	for _, template := range templates {
		if len(template.Embedding) != 3 {
			t.Fatalf("embedding not decoded: %+v", template)
		}
		switch template.EmployeeNo {
		case "user:alice":
			seenUser = true
			if template.EmployeeID >= 0 {
				t.Fatalf("account ids must be negative to avoid colliding with employees: %d", template.EmployeeID)
			}
			if template.Name != "Alice" {
				t.Fatalf("account name = %q", template.Name)
			}
		case "E001":
			if template.EmployeeID <= 0 {
				t.Fatalf("employee ids must stay positive: %d", template.EmployeeID)
			}
		default:
			t.Fatalf("unexpected trusted template: %+v", template)
		}
	}
	if !seenUser {
		t.Fatalf("the bound account face must be trusted")
	}
}
