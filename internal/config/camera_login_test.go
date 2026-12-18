package config

import (
	"net"
	"testing"
)

func TestLoadServerCameraLoginDefaultsToLoopback(t *testing.T) {
	t.Setenv("FACE_RECOGNITION_SERVER_CAMERA_LOGIN", "")
	login := LoadServerCameraLogin()
	if login.Disabled || !login.Allowed(net.ParseIP("127.0.0.1")) || !login.Allowed(net.ParseIP("::1")) {
		t.Fatalf("loopback must be allowed by default: %+v", login)
	}
	if login.Allowed(net.ParseIP("192.168.1.10")) {
		t.Fatalf("remote addresses must not be allowed by default")
	}
}

func TestLoadServerCameraLoginDisabled(t *testing.T) {
	t.Setenv("FACE_RECOGNITION_SERVER_CAMERA_LOGIN", "disabled")
	login := LoadServerCameraLogin()
	if !login.Disabled || login.Allowed(net.ParseIP("127.0.0.1")) {
		t.Fatalf("disabled must reject loopback too: %+v", login)
	}
}

func TestLoadServerCameraLoginCIDRs(t *testing.T) {
	t.Setenv("FACE_RECOGNITION_SERVER_CAMERA_LOGIN", "10.0.0.0/8, 192.168.1.5, bogus")
	login := LoadServerCameraLogin()
	if !login.Allowed(net.ParseIP("10.2.3.4")) {
		t.Fatalf("CIDR entry must be allowed")
	}
	if !login.Allowed(net.ParseIP("192.168.1.5")) {
		t.Fatalf("bare IP must become a host network")
	}
	if login.Allowed(net.ParseIP("192.168.1.6")) {
		t.Fatalf("bare IP must not allow the whole subnet")
	}
	if login.Allowed(net.ParseIP("127.0.0.1")) {
		t.Fatalf("explicit lists replace the default loopback entry")
	}
}

func TestLoadServerCameraLoginInvalidFallsBackToLoopback(t *testing.T) {
	t.Setenv("FACE_RECOGNITION_SERVER_CAMERA_LOGIN", "not-an-ip")
	login := LoadServerCameraLogin()
	if !login.Allowed(net.ParseIP("127.0.0.1")) {
		t.Fatalf("invalid configuration must fall back to loopback: %+v", login)
	}
}
