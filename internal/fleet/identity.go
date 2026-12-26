package fleet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/LinuxSuRen/face-recognition-server/internal/fleet/pb"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func serialNumber() (*big.Int, error) {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	return n.Add(n, big.NewInt(1)), nil
}

// The root persists across restarts. Never regenerate on a parse/permission error:
// a different root would orphan every previously paired desktop.
func loadAuthority(dir string) (*authority, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "authority.pem")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		serial, err := serialNumber()
		if err != nil {
			return nil, err
		}
		now := time.Now()
		root := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "Face device authority"}, NotBefore: now.Add(-5 * time.Minute), NotAfter: now.AddDate(10, 0, 0), IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
		der, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
		if err != nil {
			return nil, err
		}
		secret, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, err
		}
		data = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: secret})...)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(data)
		if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return nil, err
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || !pair.Leaf.IsCA || pair.Leaf.CheckSignatureFrom(pair.Leaf) != nil || time.Now().After(pair.Leaf.NotAfter) {
		return nil, errors.New("invalid fleet authority")
	}
	return &authority{pair.Leaf, key}, nil
}

func (a *authority) sign(pub any, hosts []string) ([]byte, string, error) {
	serial, err := serialNumber()
	if err != nil {
		return nil, "", err
	}
	now := time.Now()
	leaf := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "face-device-" + serial.Text(16)}, NotBefore: now.Add(-5 * time.Minute), NotAfter: now.AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	if leaf.NotAfter.After(a.cert.NotAfter) {
		leaf.NotAfter = a.cert.NotAfter
	}
	if len(hosts) > 0 {
		leaf.Subject.CommonName = "Face fleet"
		leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		for _, v := range hosts {
			host := strings.TrimSpace(v)
			if ip := net.ParseIP(host); ip != nil {
				leaf.IPAddresses = append(leaf.IPAddresses, ip)
			} else if host == "" || strings.ContainsAny(host, "*/: ") {
				return nil, "", fmt.Errorf("invalid fleet host %q", host)
			} else {
				leaf.DNSNames = append(leaf.DNSNames, host)
			}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, a.cert, pub, a.key)
	return der, serial.Text(16), err
}

func (a *authority) transport(hosts string) (*tls.Config, error) {
	if hosts == "" {
		hosts = "localhost,127.0.0.1"
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, _, err := a.sign(&key.PublicKey, strings.Split(hosts, ","))
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	// Bootstrap has no client certificate yet. The Connect method separately
	// requires a verified chain and an active database binding for its serial.
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven, SessionTicketsDisabled: true}, nil
}

func tokenHash(token string) string {
	b := sha256.Sum256([]byte(token))
	return hex.EncodeToString(b[:])
}
func (h *Hub) Issue(ctx context.Context, owner int64) (string, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	token := "v1." + enc.EncodeToString(h.ca.cert.Raw) + "." + enc.EncodeToString(secret[:])
	if err := h.db.CreateDeviceToken(ctx, owner, tokenHash(token), time.Now().Add(10*time.Minute)); err != nil {
		return "", err
	}
	return token, nil
}

func (h *Hub) Register(ctx context.Context, r *pb.Registration) (*pb.Identity, error) {
	name := strings.TrimSpace(r.Name)
	if name == "" || len(name) > 120 || strings.IndexFunc(name, unicode.IsControl) >= 0 || len(r.Token) > 4096 || len(r.CsrPem) > 8192 {
		return nil, status.Error(codes.InvalidArgument, "invalid registration")
	}
	switch r.Platform {
	case "linux", "darwin", "windows":
	default:
		return nil, status.Error(codes.InvalidArgument, "invalid platform")
	}
	block, _ := pem.Decode(r.CsrPem)
	if block == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid CSR")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid CSR signature")
	}
	der, serial, err := h.ca.sign(csr.PublicKey, nil)
	if err != nil {
		return nil, status.Error(codes.Internal, "certificate unavailable")
	}
	d, err := h.db.RegisterDevice(ctx, tokenHash(r.Token), name, r.Platform, serial)
	if errors.Is(err, store.ErrDeviceToken) {
		return nil, status.Error(codes.PermissionDenied, "invalid or expired token")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "registration unavailable")
	}
	return &pb.Identity{DeviceId: d.ID, CertPem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}, nil
}
