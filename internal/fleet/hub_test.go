package fleet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/fleet/pb"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCertificateBoundStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "test.db"))
	requireOK(t, err)
	defer db.Close()
	u, err := db.CreateUser(ctx, "owner", "", "", "user", true)
	requireOK(t, err)
	h, err := Start(ctx, "127.0.0.1:0", "localhost", dir, db, nil, .6)
	requireOK(t, err)
	defer h.Close()
	roots := x509.NewCertPool()
	roots.AddCert(h.ca.cert)
	client := func(cert ...tls.Certificate) pb.FleetClient {
		cfg := &tls.Config{ServerName: "localhost", MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: cert}
		conn, err := grpc.NewClient(h.addr.String(), grpc.WithNoProxy(), grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
		requireOK(t, err)
		t.Cleanup(func() { conn.Close() })
		return pb.NewFleetClient(conn)
	}
	bootstrap := client()
	hello := &pb.Report{Body: &pb.Report_Hello{Hello: &pb.Info{Capabilities: []string{"lock", "screenshot"}}}}
	rejected := func(c pb.FleetClient, want codes.Code) {
		t.Helper()
		stream, err := c.Connect(ctx)
		requireOK(t, err)
		_ = stream.Send(hello)
		_, err = stream.Recv()
		if status.Code(err) != want {
			t.Fatalf("want %s got %v", want, err)
		}
	}
	rejected(bootstrap, codes.Unauthenticated)
	token, err := h.Issue(ctx, u.ID)
	requireOK(t, err)
	r := &pb.Registration{Name: "desk", Platform: "linux", Token: token}
	if _, err := bootstrap.Register(ctx, r); status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	requireOK(t, err)
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{"localhost"}}, key)
	requireOK(t, err)
	r.CsrPem = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr})
	identity, err := bootstrap.Register(ctx, r)
	requireOK(t, err)
	if _, err := bootstrap.Register(ctx, r); status.Code(err) != codes.PermissionDenied {
		t.Fatal("token reuse", err)
	}
	block, _ := pem.Decode(identity.CertPem)
	leaf, err := x509.ParseCertificate(block.Bytes)
	requireOK(t, err)
	if len(leaf.DNSNames) > 0 || leaf.IsCA || len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Fatal("unexpected certificate privileges")
	}
	agent := client(tls.Certificate{Certificate: [][]byte{block.Bytes}, PrivateKey: key})
	stream, err := agent.Connect(ctx)
	requireOK(t, err)
	requireOK(t, stream.Send(hello))
	cmd, err := stream.Recv()
	requireOK(t, err)
	if cmd.Action != "configure" || cmd.CameraId != "" {
		t.Fatal("default capture", cmd)
	}
	id := identity.DeviceId
	if st := h.Status(id); !st.Online || len(st.Capabilities) != 1 || st.State != "idle" {
		t.Fatal(st)
	}
	rejected(agent, codes.AlreadyExists)
	if h.Control(ctx, id, "wake") == nil {
		t.Fatal("unadvertised capability accepted")
	}
	done := make(chan error, 1)
	go func() { done <- h.Control(ctx, id, "lock") }()
	cmd, err = stream.Recv()
	requireOK(t, err)
	if cmd.Action != "lock" || cmd.ExpiresMs <= time.Now().UnixMilli() {
		t.Fatal(cmd)
	}
	requireOK(t, stream.Send(&pb.Report{Body: &pb.Report_Result{Result: &pb.Result{RequestId: "stale", Ok: false}}}))
	requireOK(t, stream.Send(&pb.Report{Body: &pb.Report_Result{Result: &pb.Result{RequestId: cmd.RequestId, Ok: true}}}))
	requireOK(t, <-done)
	requireOK(t, db.RevokeDevice(ctx, id))
	h.Apply(id)
	_, err = stream.Recv()
	if status.Code(err) != codes.Unauthenticated {
		t.Fatal("revocation did not drop session", err)
	}
	rejected(agent, codes.Unauthenticated)
	if h.Status(id).Online {
		t.Fatal("still online")
	}
}

func TestAuthorityPersistence(t *testing.T) {
	dir := t.TempDir()
	a, err := loadAuthority(dir)
	requireOK(t, err)
	b, err := loadAuthority(dir)
	requireOK(t, err)
	if !a.cert.Equal(b.cert) {
		t.Fatal("root changed")
	}
	cfg, err := a.transport("face.example.test,192.0.2.1")
	requireOK(t, err)
	leaf, err := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	requireOK(t, err)
	for _, host := range []string{"face.example.test", "192.0.2.1"} {
		requireOK(t, leaf.VerifyHostname(host))
	}
	if leaf.VerifyHostname("localhost") == nil {
		t.Fatal("unexpected SAN")
	}
	requireOK(t, os.WriteFile(filepath.Join(dir, "authority.pem"), []byte("damaged"), 0600))
	if _, err := loadAuthority(dir); err == nil {
		t.Fatal("damaged authority replaced")
	}
}
