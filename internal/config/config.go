// Package config loads the server runtime configuration from the environment.
package config

import (
	"os"
	"strconv"

	auth "github.com/LinuxSuRen/face-recognition-server/internal/auth"
)

// Config carries every runtime setting of the server. All values have safe
// defaults so a bare `server` binary boots with the UI and a health endpoint.
type Config struct {
	// Addr is the HTTP listen address.
	Addr string
	// DBPath is the SQLite database file for employees and face templates.
	DBPath string
	// ModelsDir holds the YuNet / SFace ONNX files.
	ModelsDir string
	// ModelsAutoDownload fetches missing ONNX models on boot instead of
	// degrading to the models_missing engine state.
	ModelsAutoDownload bool
	// KnownThreshold is the cosine similarity above which a face matches an
	// employee (OpenCV SFace convention: 0.36 cosine is a solid match).
	KnownThreshold float64
	// UnknownThreshold is the similarity below which a face is reported as
	// unknown instead of being associated with the best candidate.
	UnknownThreshold float64
	// MaxImageBytes bounds uploaded recognition/enrollment images.
	MaxImageBytes int64
	// ServerCameraLogin decides which clients may use the server's camera
	// for face login (the camera is owned by the guard process).
	ServerCameraLogin ServerCameraLogin
}

// Load reads the configuration from environment variables, applying defaults
// for anything missing or malformed. Invalid numbers never abort startup:
// the default wins and the misconfiguration is visible in /healthz.
func Load() Config {
	return Config{
		Addr:               envString("FACE_RECOGNITION_ADDR", ":8080"),
		DBPath:             envString("FACE_RECOGNITION_DB", "data/faces.sqlite3"),
		ModelsDir:          envString("FACE_RECOGNITION_MODELS", "models"),
		ModelsAutoDownload: envString("FACE_RECOGNITION_MODELS_AUTO_DOWNLOAD", "enabled") != "disabled",
		KnownThreshold:     envFloat("FACE_RECOGNITION_KNOWN_THRESHOLD", 0.45),
		UnknownThreshold:   envFloat("FACE_RECOGNITION_UNKNOWN_THRESHOLD", 0.35),
		MaxImageBytes:      int64(envFloat("FACE_RECOGNITION_MAX_IMAGE_MB", 10) * 1024 * 1024),
		ServerCameraLogin:  LoadServerCameraLogin(),
	}
}

func envString(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func envFloat(key string, fallback float64) float64 {
	value, err := strconv.ParseFloat(os.Getenv(key), 64)
	if err != nil {
		return fallback
	}
	return value
}

// LoadAuthEnabled reports whether browser-session auth is on (default
// enabled); FACE_RECOGNITION_AUTH=disabled is the escape hatch for
// single-user deployments and tests.
func LoadAuthEnabled() bool {
	return envString("FACE_RECOGNITION_AUTH", "enabled") != "disabled"
}

// AdminPasswordOverride returns the operator-supplied bootstrap password, or
// "" when none is configured. Callers generate a random password in that case
// instead of falling back to a shared default.
func AdminPasswordOverride() string {
	return os.Getenv("FACE_RECOGNITION_ADMIN_PASSWORD")
}

// LoadOIDC reads the federated login configuration (any standards
// compliant issuer, e.g. home-gate); empty issuer disables SSO.
func LoadOIDC() auth.OIDCConfig {
	return auth.OIDCConfig{
		Issuer:       os.Getenv("FACE_RECOGNITION_OIDC_ISSUER"),
		ClientID:     os.Getenv("FACE_RECOGNITION_OIDC_CLIENT_ID"),
		ClientSecret: os.Getenv("FACE_RECOGNITION_OIDC_CLIENT_SECRET"),
		RedirectURL:  os.Getenv("FACE_RECOGNITION_OIDC_REDIRECT_URL"),
		Scopes:       os.Getenv("FACE_RECOGNITION_OIDC_SCOPES"),
	}
}
