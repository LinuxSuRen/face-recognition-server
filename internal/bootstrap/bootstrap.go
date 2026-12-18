// Package bootstrap issues the one-time administrator credential.
//
// A fresh deployment must never share a documented password: the first boot
// generates a random one, prints it once, and leaves it in a 0600 file next to
// the face database so an operator who missed the console output can still
// find it. The file is deleted as soon as the password is changed, which is
// what bounds the credential's lifetime.
package bootstrap

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
)

// AdminUsername is the account seeded on the first boot.
const AdminUsername = "admin"

// PasswordFileName is the credential file placed beside the face database.
const PasswordFileName = "initial-admin-password"

// passwordLength is comfortably above the 16 character floor; the four
// character classes below are mixed in and the result is shuffled.
const passwordLength = 20

// character sets exclude the glyphs that are routinely misread when a password
// is copied off a screen: 0/O, 1/l/I.
var (
	upperClass   = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	lowerClass   = "abcdefghijkmnopqrstuvwxyz"
	digitClass   = "23456789"
	symbolClass  = "!@#$%^&*-_=+"
	allPassChars = upperClass + lowerClass + digitClass + symbolClass
)

// GeneratePassword returns a cryptographically random password containing at
// least one upper case letter, lower case letter, digit and symbol.
func GeneratePassword() (string, error) {
	if passwordLength < 4 {
		return "", errors.New("password length must leave room for every character class")
	}
	password := make([]byte, 0, passwordLength)
	for _, class := range []string{upperClass, lowerClass, digitClass, symbolClass} {
		ch, err := randomChar(class)
		if err != nil {
			return "", err
		}
		password = append(password, ch)
	}
	for len(password) < passwordLength {
		ch, err := randomChar(allPassChars)
		if err != nil {
			return "", err
		}
		password = append(password, ch)
	}
	if err := shuffle(password); err != nil {
		return "", err
	}
	return string(password), nil
}

func randomChar(set string) (byte, error) {
	index, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
	if err != nil {
		return 0, fmt.Errorf("reading random bytes: %w", err)
	}
	return set[index.Int64()], nil
}

// shuffle applies a Fisher-Yates pass with crypto/rand, so the mandatory
// leading classes do not survive as a predictable prefix.
func shuffle(value []byte) error {
	for i := len(value) - 1; i > 0; i-- {
		index, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return fmt.Errorf("reading random bytes: %w", err)
		}
		j := index.Int64()
		value[i], value[j] = value[j], value[i]
	}
	return nil
}

// FilePath returns the credential file location for a database path, so the
// file lives in the runtime data directory (a volume in containers) instead of
// the working directory.
func FilePath(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), PasswordFileName)
}

// WritePasswordFile stores the one-time credential with 0600 permissions and
// returns its path. The directory is created when missing; the mode is also
// enforced for a file that already existed with looser permissions.
func WritePasswordFile(dbPath, password string) (string, error) {
	path := FilePath(dbPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("creating credential directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(password+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("writing credential file: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("tightening credential file mode: %w", err)
	}
	return path, nil
}

// RemovePasswordFile deletes the credential file after a successful password
// change. A missing file is not an error: the env-provided password never
// produced one, and a second change must stay a no-op.
func RemovePasswordFile(dbPath string) error {
	if err := os.Remove(FilePath(dbPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing credential file: %w", err)
	}
	return nil
}
