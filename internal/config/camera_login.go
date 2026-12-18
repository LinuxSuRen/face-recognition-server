package config

import (
	"net"
	"os"
	"strings"
)

// ServerCameraLogin controls which clients may use the server's own camera
// for face login. That only makes sense when the browser runs on the machine
// that owns the camera, so the default allows loopback only; a comma
// separated CIDR list extends it to kiosk networks and "disabled" turns the
// feature off entirely (the browser camera keeps working).
type ServerCameraLogin struct {
	// Disabled turns server-camera login off.
	Disabled bool
	// Networks that may call the capture endpoints.
	Networks []*net.IPNet
}

// Allowed reports whether ip may use the server camera for face login.
func (c ServerCameraLogin) Allowed(ip net.IP) bool {
	if c.Disabled || ip == nil {
		return false
	}
	for _, network := range c.Networks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// LoadServerCameraLogin reads FACE_RECOGNITION_SERVER_CAMERA_LOGIN:
//
//	loopback (default)        127.0.0.0/8 and ::1/128
//	disabled                  no client may use the server camera
//	10.0.0.0/8,192.168.1.5    explicit CIDR/IP allow list (kiosk networks)
func LoadServerCameraLogin() ServerCameraLogin {
	raw := strings.TrimSpace(os.Getenv("FACE_RECOGNITION_SERVER_CAMERA_LOGIN"))
	switch {
	case raw == "", strings.EqualFold(raw, "loopback"):
		return ServerCameraLogin{Networks: mustNetworks("127.0.0.0/8", "::1/128")}
	case strings.EqualFold(raw, "disabled"), strings.EqualFold(raw, "off"):
		return ServerCameraLogin{Disabled: true}
	}
	networks := parseNetworks(raw)
	if len(networks) == 0 {
		return ServerCameraLogin{Networks: mustNetworks("127.0.0.0/8", "::1/128")}
	}
	return ServerCameraLogin{Networks: networks}
}

// parseNetworks turns "a/b,c,1.2.3.4" into networks, skipping bad entries.
func parseNetworks(raw string) []*net.IPNet {
	networks := make([]*net.IPNet, 0, 4)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			if _, network, err := net.ParseCIDR(part); err == nil {
				networks = append(networks, network)
			}
			continue
		}
		ip := net.ParseIP(part)
		if ip == nil {
			continue
		}
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		networks = append(networks, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return networks
}

func mustNetworks(cidrs ...string) []*net.IPNet {
	networks := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		if _, network, err := net.ParseCIDR(cidr); err == nil {
			networks = append(networks, network)
		}
	}
	return networks
}
