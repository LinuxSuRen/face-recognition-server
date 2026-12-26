package desktop

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/desktop/pb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type discoveryRPC struct {
	pb.DesktopClient
	features   []string
	featureErr error
	cameras    func(context.Context) (*pb.Devices, error)
}

func (r discoveryRPC) Capabilities(context.Context, *pb.Empty, ...grpc.CallOption) (*pb.Features, error) {
	return &pb.Features{Available: r.features}, r.featureErr
}

func (r discoveryRPC) Cameras(ctx context.Context, _ *pb.Empty, _ ...grpc.CallOption) (*pb.Devices, error) {
	return r.cameras(ctx)
}

func TestDiscoveryPartialResults(t *testing.T) {
	const secret = "private.example:1234"
	agents := Agents{
		"working": {rpc: discoveryRPC{features: []string{"wake", secret, "camera", "camera", "lock"}, cameras: func(context.Context) (*pb.Devices, error) {
			return &pb.Devices{Cameras: []*pb.Camera{{Id: "two"}, {Id: "/one"}, {Id: "two"}, {Id: ""}, {Id: "bad\n"}}}, nil
		}}},
		"disabled": {rpc: discoveryRPC{features: []string{"locked", "screenshot"}}},
		"empty":    {rpc: discoveryRPC{features: []string{"camera"}, cameras: func(context.Context) (*pb.Devices, error) { return &pb.Devices{}, nil }}},
		"broken": {rpc: discoveryRPC{features: []string{"camera"}, cameras: func(context.Context) (*pb.Devices, error) {
			return nil, status.Error(codes.Unavailable, "device operation failed")
		}}},
		"offline": {rpc: discoveryRPC{featureErr: status.Error(codes.Unavailable, secret)}},
	}
	sources, reports := agents.Discover(t.Context())
	if !slices.Equal(sources, []string{"agent://working/%2Fone", "agent://working/two"}) {
		t.Fatalf("sources: %v", sources)
	}
	want := []Diagnostic{
		{"broken", "camera_error", []string{"camera"}, 0},
		{"disabled", "camera_disabled", []string{"locked", "screenshot"}, 0},
		{"empty", "no_cameras", []string{"camera"}, 0},
		{"offline", "offline", []string{}, 0},
		{"working", "ok", []string{"lock", "wake", "camera"}, 2},
	}
	if !reflect.DeepEqual(reports, want) {
		t.Fatalf("diagnostics: %+v", reports)
	}
	data, err := json.Marshal(reports)
	if err != nil || strings.Contains(string(data), secret) {
		t.Fatalf("diagnostic encoding: %s %v", data, err)
	}
}

func TestDiscoveryStalledAndHealthy(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	started := make(chan struct{})
	agents := Agents{
		"a": {rpc: discoveryRPC{features: []string{"camera"}, cameras: func(ctx context.Context) (*pb.Devices, error) {
			close(started)
			<-ctx.Done()
			return nil, status.FromContextError(ctx.Err()).Err()
		}}},
		"b": {rpc: discoveryRPC{featureErr: status.Error(codes.Unimplemented, "legacy"), cameras: func(ctx context.Context) (*pb.Devices, error) {
			select {
			case <-started:
				cancel() // interrupt the stalled peer only after both calls started
				return &pb.Devices{Cameras: []*pb.Camera{{Id: "one"}}}, nil
			case <-ctx.Done():
				return nil, status.FromContextError(ctx.Err()).Err()
			}
		}}},
	}
	sources, reports := agents.Discover(ctx)
	if ctx.Err() != context.Canceled || !slices.Equal(sources, []string{"agent://b/one"}) || len(reports) != 2 || reports[0].Status != "offline" || reports[1].Status != "ok" {
		t.Fatalf("discovery: %v %+v (%v)", sources, reports, ctx.Err())
	}
}
