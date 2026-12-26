package guard

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/desktop"
	"github.com/LinuxSuRen/face-recognition-server/internal/desktop/pb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

const cameraID = "/dev/test +%2F"
const remoteSpec = "agent://desk/%2Fdev%2Ftest%20+%252F"

type simulatedDesktop struct {
	pb.UnimplementedDesktopServer
	frame                []byte
	locks, wakes, probes atomic.Int32
	cancelled            atomic.Bool
}

func (s *simulatedDesktop) Lock(context.Context, *pb.Empty) (*pb.Empty, error) {
	s.locks.Add(1)
	return &pb.Empty{}, nil
}

func (s *simulatedDesktop) Wake(context.Context, *pb.Empty) (*pb.Empty, error) {
	s.wakes.Add(1)
	return &pb.Empty{}, nil
}

func (s *simulatedDesktop) Locked(context.Context, *pb.Empty) (*pb.State, error) {
	s.probes.Add(1)
	return &pb.State{Locked: s.locks.Load() > 0}, nil
}

func (s *simulatedDesktop) Capabilities(context.Context, *pb.Empty) (*pb.Features, error) {
	return &pb.Features{Available: []string{"camera", "wake", "lock", "locked"}}, nil
}

func (s *simulatedDesktop) Cameras(context.Context, *pb.Empty) (*pb.Devices, error) {
	return &pb.Devices{Cameras: []*pb.Camera{{Id: cameraID}}}, nil
}

func (s *simulatedDesktop) Stream(cam *pb.Camera, stream grpc.ServerStreamingServer[pb.Image]) error {
	if cam.Id != cameraID {
		return status.Error(codes.NotFound, "camera")
	}
	defer s.cancelled.Store(true)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case <-tick.C:
			if err := stream.Send(&pb.Image{Jpeg: s.frame, UnixMillis: time.Now().UnixMilli()}); err != nil {
				return err
			}
		}
	}
}

// Use a temporary self-signed identity trusted only by this loopback server and client.
func startDesktop(t *testing.T, device *simulatedDesktop) (desktop.Agents, *grpc.Server) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"desk.test"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certPEM)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12})))
	pb.RegisterDesktopServer(server, device)
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := write("cert.pem", certPEM)
	config := map[string]string{"address": listener.Addr().String(), "server_name": "desk.test", "ca": path, "cert": path}
	load := func() (desktop.Agents, error) {
		data, err := json.Marshal(map[string]any{"desk": config})
		if err != nil {
			t.Fatal(err)
		}
		return desktop.Load(write("agents.json", data))
	}
	if _, err := load(); err == nil {
		t.Fatal("accepted missing client key")
	}
	config["key"] = write("key.pem", keyPEM)
	config["server_name"] = "other.test"
	bad, err := load()
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	if sources, reports := bad.Discover(t.Context()); len(sources) != 0 || len(reports) != 1 || reports[0].Status != "tls_error" {
		t.Fatalf("wrong SAN: %v %+v", sources, reports)
	}
	if err := bad["desk"].Lock(t.Context()); err == nil || !strings.Contains(err.Error(), "FACE-4202") || strings.Contains(err.Error(), "rpc") {
		t.Fatalf("hostname verification or error redaction failed: %v", err)
	}
	config["server_name"] = "desk.test"
	agents, err := load()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agents.Close)
	return agents, server
}

func TestDesktopAgentMTLS(t *testing.T) {
	device := &simulatedDesktop{frame: testFrame(t)}
	agents, server := startDesktop(t, device)
	ctx := t.Context()
	if items := agents.Sources(ctx); len(items) != 1 || items[0] != remoteSpec {
		t.Fatalf("sources: %v", items)
	}
	local, wake := &fakeLocker{}, &fakeWaker{}
	m := New(Options{Agents: agents, Locker: local, Waker: wake, Analyzer: staticAnalyzer(Verdict{Unknown: 1}), AnalysisEvery: 20 * time.Millisecond})
	defer m.Stop()
	options, reports := m.DiscoverSources(ctx, remoteSpec)
	if !containsSource(options, remoteSpec) || len(reports) != 1 || reports[0].Status != "ok" || reports[0].CameraCount != 1 {
		t.Fatalf("discovery: %v %+v", options, reports)
	}
	settings := Settings{Enabled: true, Source: remoteSpec, LockAfterSeconds: 1}
	if err := m.Configure(settings); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "remote auto lock", func() bool { return device.locks.Load() == 1 })
	if device.probes.Load() == 0 || device.wakes.Load() != 0 || m.Status().Locker != "agent://desk" {
		t.Fatal("incorrect automatic control routing")
	}
	if s := m.CameraStatus(); s.Available || s.Source != "" || m.Latest() != nil {
		t.Fatalf("exposed remote camera to login: %+v", s)
	}
	if _, err := m.CaptureFrames(ctx, 1, 0); err == nil {
		t.Fatal("remote face login enabled")
	}
	if locked, known := m.Locked(ctx); !known || !locked {
		t.Fatal("remote lock not reflected")
	}
	if err := m.ManualLock(ctx); err != nil || device.locks.Load() != 2 {
		t.Fatalf("lock: %v", err)
	}
	if err := m.WakeDisplay(ctx); err != nil || device.wakes.Load() != 1 {
		t.Fatalf("wake: %v", err)
	}
	m.Stop()
	waitFor(t, time.Second, "stream not cancelled", device.cancelled.Load)
	server.Stop()
	options, reports = m.DiscoverSources(ctx, remoteSpec)
	if !containsSource(options, remoteSpec) || len(reports) != 1 || reports[0].Status != "offline" || reports[0].CameraCount != 0 {
		t.Fatalf("offline discovery: %v %+v", options, reports)
	}
	if m.ManualLock(ctx) == nil || m.WakeDisplay(ctx) == nil {
		t.Fatal("offline remote accepted controls")
	}
	if _, known := m.Locked(ctx); known || local.lockCount() != 0 || wake.count() != 0 {
		t.Fatal("offline remote fell back to local")
	}
}

func TestDesktopAgentInvalidSource(t *testing.T) {
	for _, spec := range []string{"agent://desk/", "agent://desk/a/b", "agent://desk/%zz", "agent://desk/id?host=x", "agent://user@host/id", "agent://host:123/id", "agent://desk/id#x"} {
		if err := (Settings{Source: spec}).Validate(); err == nil {
			t.Errorf("accepted %s", spec)
		}
	}
	if err := (Settings{Source: remoteSpec, WakeOnTrusted: true}).Validate(); err == nil {
		t.Fatal("accepted automatic remote wake")
	}
	m := New(Options{Settings: Settings{Source: remoteSpec}, Locker: &fakeLocker{}, Waker: &fakeWaker{}})
	if m.ManualLock(t.Context()) == nil || m.WakeDisplay(t.Context()) == nil {
		t.Fatal("missing alias routed to local desktop")
	}
}
