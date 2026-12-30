package desktop

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/LinuxSuRen/face-recognition-server/internal/desktop/pb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Diagnostic is the public allowlist; endpoint details and RPC errors stay local.
type Diagnostic struct {
	Alias        string   `json:"alias"`
	Status       string   `json:"status"`
	Capabilities []string `json:"capabilities"`
	CameraCount  int      `json:"camera_count"`
}

// Discover gives each alias its own deadline and writes disjoint result slots.
func (a Agents) Discover(ctx context.Context) ([]string, []Diagnostic) {
	const maxConcurrent = 8
	aliases := slices.Sorted(maps.Keys(a))
	diagnostics := make([]Diagnostic, len(a))
	cameras := make([][]string, len(a))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(maxConcurrent, len(a)) {
		wg.Go(func() {
			for i := range jobs {
				alias := aliases[i]
				cameras[i], diagnostics[i] = a[alias].discover(ctx, alias)
			}
		})
	}
	for i := range aliases {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	sources := slices.Concat(cameras...)
	slices.Sort(sources)
	return sources, diagnostics
}

func (c *Client) discover(ctx context.Context, alias string) ([]string, Diagnostic) {
	d := Diagnostic{Alias: alias, Status: "offline", Capabilities: []string{}}
	if ctx.Err() != nil {
		return nil, d
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	features, err := c.rpc.Capabilities(ctx, &pb.Empty{})
	if err == nil {
		for _, name := range []string{"lock", "locked", "wake", "unlock", "camera", "screenshot"} {
			if slices.Contains(features.GetAvailable(), name) {
				d.Capabilities = append(d.Capabilities, name)
			}
		}
		if !slices.Contains(d.Capabilities, "camera") {
			d.Status = "camera_disabled"
			return nil, d
		}
	} else if status.Code(err) != codes.Unimplemented {
		c.failure("capabilities", err)
		d.Status = discoveryFailure(err)
		return nil, d
	}
	// Older agents without Capabilities can still enumerate cameras.
	devices, err := c.rpc.Cameras(ctx, &pb.Empty{})
	if err != nil {
		c.failure("cameras", err)
		d.Status = discoveryFailure(err)
		// Agent v0.1.0 also uses Unavailable for a failed FFmpeg probe.
		// Its application status is distinct from a transport outage.
		if status.Code(err) == codes.Unavailable && status.Convert(err).Message() == "device operation failed" {
			d.Status = "camera_error"
		}
		return nil, d
	}
	var sources []string
	for _, cam := range devices.GetCameras() {
		spec := "agent://" + alias + "/" + url.PathEscape(cam.GetId())
		if _, _, err := Parse(spec); err == nil {
			sources = append(sources, spec)
		}
	}
	slices.Sort(sources)
	sources = slices.Compact(sources)
	d.CameraCount = len(sources)
	d.Status = "ok"
	if d.CameraCount == 0 {
		d.Status = "no_cameras"
	}
	return sources, d
}

func discoveryFailure(err error) string {
	switch status.Code(err) {
	case codes.Unavailable:
		// gRPC flattens handshake errors (including x509.HostnameError) into
		// the transport status rather than retaining an unwrap chain.
		msg := status.Convert(err).Message()
		if strings.Contains(msg, "authentication handshake failed") || strings.Contains(msg, "tls:") || strings.Contains(msg, "x509:") {
			return "tls_error"
		}
		return "offline"
	case codes.Canceled, codes.DeadlineExceeded:
		return "offline"
	case codes.Unimplemented, codes.PermissionDenied:
		return "camera_disabled"
	default:
		return "camera_error"
	}
}
