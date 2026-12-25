package secureweb

import (
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// One replacement publishes settings and their keys together, never a mixed pair.
type state struct {
	Config
	CA, Local, Custom material
}

type material struct{ Cert, Key string }

const filename = "https.json"

var errStorage = errors.New("无法安全读写 HTTPS 配置，请检查专用目录和文件权限")

func load(dir string) (*state, error) {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !info.IsDir() {
		return nil, errStorage
	}
	path := filepath.Join(dir, filename)
	info, err = os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errStorage
	}
	if os.Chmod(dir, 0700) != nil || os.Chmod(path, 0600) != nil {
		return nil, errStorage
	}
	data, err := os.ReadFile(path)
	var saved state
	if err != nil || json.Unmarshal(data, &saved) != nil {
		return nil, errStorage
	}
	return &saved, nil
}

func save(dir string, s state) error {
	if os.MkdirAll(dir, 0700) != nil {
		return errStorage
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || os.Chmod(dir, 0700) != nil {
		return errStorage
	}
	f, err := os.CreateTemp(dir, ".https-*")
	if err != nil {
		return errStorage
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(s)
	if info, statErr := f.Stat(); statErr != nil || info.Size() > 1<<20 {
		err = errStorage
	}
	if err == nil {
		err = f.Sync()
	}
	if f.Close() != nil || err != nil || os.Rename(f.Name(), filepath.Join(dir, filename)) != nil {
		return errStorage
	}
	return nil
}

func describe(s state, suggested []string) Status {
	return Status{Enabled: s.Enabled, Mode: s.Mode, Port: s.Port, KeepHTTP: s.KeepHTTP, Hosts: s.Hosts, SuggestedHosts: suggested, URLs: []string{}, CustomReady: s.Custom.Cert != "" && s.Custom.Key != ""}
}

var loopback = []string{"localhost", "127.0.0.1", "::1"}

func suggestedHosts(bind string) []string {
	hosts := slices.Clone(loopback)
	ip := net.ParseIP(bind)
	if bind != "" && !ip.IsUnspecified() {
		hosts = append(hosts, bind)
	} else {
		addrs, _ := net.InterfaceAddrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.IsPrivate() {
				hosts = append(hosts, n.IP.String())
			}
		}
	}
	return ordered(hosts)
}

func ordered(names []string) []string {
	slices.SortFunc(names, func(a, b string) int {
		other := func(s string) bool { return s == "localhost" || net.ParseIP(s).IsLoopback() }
		if other(a) != other(b) {
			if other(a) {
				return 1
			}
			return -1
		}
		return strings.Compare(a, b)
	})
	return slices.Compact(names)
}

func validDNS(s string) bool {
	if len(s) > 253 || strings.Trim(s, ".0123456789") == "" {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if len(part) == 0 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func canonical(hosts []string) ([]string, error) {
	result := []string{}
	if len(hosts) > 131 {
		return nil, errors.New("证书地址过多")
	}
	for _, raw := range hosts {
		h := strings.ToLower(strings.TrimSpace(raw))
		if ip, err := netip.ParseAddr(h); err == nil && ip.Zone() == "" && (ip.IsGlobalUnicast() || ip.IsLoopback()) {
			h = ip.Unmap().String()
		} else if !validDNS(h) {
			return nil, errors.New("请填写有效的域名或 IP 地址，不含协议、端口和路径")
		}
		result = append(result, h)
	}
	result = ordered(result)
	if len(result) > 128 {
		return nil, errors.New("证书地址过多")
	}
	return result, nil
}

func urls(bind string, hosts []string, port int) []string {
	result := []string{}
	ip := net.ParseIP(bind)
	for _, host := range hosts {
		h := net.ParseIP(host)
		// DNS aliases may legitimately resolve to the bound interface. Never
		// resolve user-supplied names here or advertise other literal IPs.
		if bind != "" && !ip.IsUnspecified() && h != nil && !ip.Equal(h) {
			continue
		}
		if host == "localhost" && ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() {
			continue
		}
		if ip != nil && ip.To4() != nil && h != nil && h.To4() == nil {
			continue
		}
		result = append(result, "https://"+net.JoinHostPort(host, strconv.Itoa(port)))
	}
	return result
}
