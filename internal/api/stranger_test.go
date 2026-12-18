package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// TestStrangerAutoEnrollmentUsesTheLiveModelVersion makes sure the merged
// stranger tracker creates working employee profiles: the promoted template
// must carry the engine version (otherwise both recognition and the guard
// filter it out) and the profile must be flagged auto_enrolled.
func TestStrangerAutoEnrollmentUsesTheLiveModelVersion(t *testing.T) {
	fake := &fakeEngine{faces: []engine.ExtractedFace{goodFace()}}
	handler, faces := newTestRouter(t, fake)

	var known map[string]any
	for attempt := 0; attempt < 3; attempt++ {
		recorder := doUpload(t, handler, "POST", "/api/v1/faces/recognize", "image", testImagePNG(t, 512))
		if recorder.Code != http.StatusOK {
			t.Fatalf("recognize %d = %d: %s", attempt+1, recorder.Code, recorder.Body.String())
		}
		payload := decodeBody(t, recorder)
		known, _ = payload["faces"].([]any)[0].(map[string]any)
	}
	if known["recognition_status"] != "known" {
		t.Fatalf("the third sighting must promote the stranger: %v", known)
	}
	if name, _ := known["name"].(string); name == "" {
		t.Fatalf("promoted stranger needs a name: %v", known)
	}

	employees, total, err := faces.ListEmployees(context.Background(), store.EmployeeFilter{
		IncludeDisabled: true,
		Page:            1,
		PageSize:        10,
	})
	if err != nil || total != 1 {
		t.Fatalf("employees: total=%d err=%v", total, err)
	}
	promoted := employees[0]
	if !promoted.AutoEnrolled {
		t.Fatalf("promoted profile must be auto_enrolled: %+v", promoted)
	}
	templates, err := faces.ListTemplates(context.Background(), promoted.ID)
	if err != nil || len(templates) != 1 {
		t.Fatalf("templates: %v %+v", err, templates)
	}
	if templates[0].ModelVersion != fake.ModelVersion() {
		t.Fatalf("template model version = %q, want %q",
			templates[0].ModelVersion, fake.ModelVersion())
	}

	// a later recognition is now known through the version-matching template
	recorder := doUpload(t, handler, "POST", "/api/v1/faces/recognize", "image", testImagePNG(t, 512))
	payload := decodeBody(t, recorder)
	face := payload["faces"].([]any)[0].(map[string]any)
	if face["recognition_status"] != "known" {
		t.Fatalf("the promoted employee must be reusable by recognition: %v", face)
	}
}
