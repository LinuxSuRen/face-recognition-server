package store

import (
	"errors"
	"testing"
	"time"
)

func TestEmployeeBindingLifecycle(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	admin := WithBindingAdmin(ctx)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	u, err := s.CreateUser(ctx, "u", "", "", "user", true)
	check(err)
	v, err := s.CreateUser(ctx, "v", "", "", "user", true)
	check(err)
	personal := UserFaceEnrollment{Embedding: []float32{0, 1}, ModelVersion: "m", Image: []byte{1}}
	_, err = s.AddUserFace(ctx, u.ID, personal)
	check(err)
	a, err := s.CreateEmployee(ctx, "A", "甲", "", true)
	check(err)
	b, err := s.CreateEmployee(ctx, "B", "乙", "", true)
	check(err)
	sample := Enrollment{Embedding: []float32{1, 0}, ModelVersion: "m"}
	first, err := s.AddTemplate(ctx, a.ID, sample)
	check(err)
	_, err = s.AddTemplate(ctx, b.ID, sample)
	check(err)
	check(s.SetBoundEmployee(ctx, u.ID, &a.ID))
	faces := func(n int, employee int64) []UserFace {
		t.Helper()
		rows, err := s.AllUserFaces(ctx)
		check(err)
		if len(rows) != n {
			t.Fatalf("login samples %d want %d", len(rows), n)
		}
		for _, f := range rows {
			if f.UserID != u.ID || f.EmployeeID != employee {
				t.Fatalf("wrong login source: %+v", f)
			}
		}
		return rows
	}
	old := faces(1, a.ID)[0]
	if _, err = s.AddUserFace(ctx, u.ID, personal); !errors.Is(err, ErrBoundFace) {
		t.Fatal(err)
	}
	if _, err = s.AddTemplate(ctx, a.ID, sample); !errors.Is(err, ErrBoundFace) {
		t.Fatal(err)
	}
	if err = s.DeleteTemplate(ctx, a.ID, first.ID); err == nil {
		t.Fatal("ordinary sample deletion")
	}
	_, err = s.AddTemplate(admin, a.ID, sample)
	check(err)
	faces(2, a.ID)
	check(s.DeleteTemplate(admin, a.ID, first.ID))
	faces(1, a.ID)
	if err = s.CreateFaceSession(ctx, "stale", old, time.Hour); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	off := false
	_, err = s.UpdateEmployee(admin, a.ID, EmployeeUpdate{Enabled: &off})
	check(err)
	faces(0, 0)
	check(s.SetBoundEmployee(ctx, v.ID, &b.ID))
	if err = s.SetBoundEmployee(ctx, u.ID, &b.ID); !errors.Is(err, ErrBindingConflict) {
		t.Fatal(err)
	}
	current, err := s.BoundEmployee(ctx, u.ID)
	check(err)
	if current == nil || current.ID != a.ID {
		t.Fatal("replacement lost previous link")
	}
	check(s.SetBoundEmployee(ctx, v.ID, nil))
	check(s.SetBoundEmployee(ctx, u.ID, &b.ID))
	faces(1, b.ID)
	check(s.DeleteEmployee(admin, b.ID))
	faces(1, 0)
	current, err = s.BoundEmployee(ctx, u.ID)
	check(err)
	if current != nil {
		t.Fatal("dangling binding")
	}
}
