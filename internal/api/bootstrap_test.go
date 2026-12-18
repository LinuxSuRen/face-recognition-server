package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/auth"
	"github.com/LinuxSuRen/face-recognition-server/internal/bootstrap"
)

// adminID resolves the bootstrapped admin's row so tests can target PATCH.
func (h *authHarness) adminID(t *testing.T) int64 {
	t.Helper()
	users, _, err := h.store.ListUsers(t.Context(), 1, 10)
	if err != nil {
		t.Fatalf("listing users: %v", err)
	}
	for _, user := range users {
		if user.Username == bootstrap.AdminUsername {
			return user.ID
		}
	}
	t.Fatalf("bootstrap admin not found in %+v", users)
	return 0
}

func (h *authHarness) patchPassword(t *testing.T, userID int64, password string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"password": password})
	response := h.do(t, "PATCH", "/api/v1/users/"+strconv.FormatInt(userID, 10), body)
	if response.Code != 200 {
		t.Fatalf("patching password returned %d body %s", response.Code, response.Body.String())
	}
}

// TestAdminPasswordChangeRemovesInitialCredential covers the second half of the
// bootstrap credential's lifecycle: once the admin sets their own password the
// one-time file must disappear.
func TestAdminPasswordChangeRemovesInitialCredential(t *testing.T) {
	h := newAuthHarness(t)
	h.login(t, "admin", "admin-pw")

	path, err := bootstrap.WritePasswordFile(h.dbPath, "generated-initial")
	if err != nil {
		t.Fatalf("seeding credential file: %v", err)
	}
	h.patchPassword(t, h.adminID(t), "chosen-by-the-admin")

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("initial credential must be deleted after a password change, got %v", err)
	}
}

// TestOtherUserPasswordChangeKeepsInitialCredential makes sure a reset of a
// regular account does not throw away the admin's recoverable credential.
func TestOtherUserPasswordChangeKeepsInitialCredential(t *testing.T) {
	h := newAuthHarness(t)
	h.login(t, "admin", "admin-pw")

	hash, err := auth.HashPassword("alice-pw")
	if err != nil {
		t.Fatalf("hashing: %v", err)
	}
	alice, err := h.store.CreateUser(t.Context(), "alice", "Alice", hash, "user", true)
	if err != nil {
		t.Fatalf("creating alice: %v", err)
	}
	path, err := bootstrap.WritePasswordFile(h.dbPath, "generated-initial")
	if err != nil {
		t.Fatalf("seeding credential file: %v", err)
	}

	h.patchPassword(t, alice.ID, "alice-new-pw")

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("initial credential must survive another user's reset: %v", err)
	}
}

func TestAdminPasswordChangeToleratesMissingCredentialFile(t *testing.T) {
	h := newAuthHarness(t)
	h.login(t, "admin", "admin-pw")

	h.patchPassword(t, h.adminID(t), "another-password")

	if _, err := os.Stat(filepath.Join(filepath.Dir(h.dbPath), bootstrap.PasswordFileName)); !os.IsNotExist(err) {
		t.Fatalf("no credential file should be created, got %v", err)
	}
}
