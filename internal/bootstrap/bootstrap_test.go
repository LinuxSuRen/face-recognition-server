package bootstrap

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneratePasswordMeetsPolicy(t *testing.T) {
	seen := make(map[string]bool)
	for range 200 {
		password, err := GeneratePassword()
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if len(password) < 16 {
			t.Fatalf("password %q is shorter than 16 characters", password)
		}
		var upper, lower, digit, symbol bool
		for _, ch := range password {
			switch {
			case strings.ContainsRune(upperClass, ch):
				upper = true
			case strings.ContainsRune(lowerClass, ch):
				lower = true
			case strings.ContainsRune(digitClass, ch):
				digit = true
			case strings.ContainsRune(symbolClass, ch):
				symbol = true
			default:
				t.Fatalf("password %q contains a character outside the allowed sets", password)
			}
			if strings.ContainsRune("0O1lI", ch) {
				t.Fatalf("password %q contains a confusable character %q", password, ch)
			}
		}
		if !upper || !lower || !digit || !symbol {
			t.Fatalf("password %q misses a character class", password)
		}
		if seen[password] {
			t.Fatalf("password %q repeated in 200 draws, the random source is broken", password)
		}
		seen[password] = true
	}
}

func TestWritePasswordFileIsPrivate(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "data", "faces.sqlite3")
	path, err := WritePasswordFile(dbPath, "Xk9-mP2xample-pass")
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if want := filepath.Join(filepath.Dir(dbPath), PasswordFileName); path != want {
		t.Fatalf("credential path = %q, want %q", path, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("credential mode = %o, want 600", mode)
	}
	content, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(content)) != "Xk9-mP2xample-pass" {
		t.Fatalf("credential content = %q, err = %v", content, err)
	}
}

func TestRemovePasswordFileToleratesMissing(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "faces.sqlite3")
	if _, err := WritePasswordFile(dbPath, "temporary"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := RemovePasswordFile(dbPath); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(FilePath(dbPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("credential must be gone, got %v", err)
	}
	if err := RemovePasswordFile(dbPath); err != nil {
		t.Fatalf("second remove must be a no-op, got %v", err)
	}
}
