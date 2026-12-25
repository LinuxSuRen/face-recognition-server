package secureweb

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"
)

var (
	errCert     = errors.New("证书或私钥无效，请检查 PEM 格式、有效期、证书链和密钥是否匹配")
	errCA       = errors.New("本地根证书不可用，请检查证书有效期和系统时间")
	errGenerate = errors.New("无法生成本地证书，请检查服务日志或联系管理员")
)

func fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return strings.ReplaceAll(fmt.Sprintf("% X", sum[:]), " ", ":")
}

// x509keypairleaf=0 disables automatic Leaf parsing in crypto/tls.
func pair(m material) (tls.Certificate, error) {
	c, err := tls.X509KeyPair([]byte(m.Cert), []byte(m.Key))
	if err == nil && c.Leaf == nil {
		c.Leaf, err = x509.ParseCertificate(c.Certificate[0])
	}
	return c, err
}

func prepare(old state, c Config, suggested []string, now time.Time) (state, *tls.Certificate, []byte, error) {
	if c.Port < 1 || c.Port > 65535 {
		return old, nil, nil, errors.New("HTTPS 端口必须在 1 到 65535 之间")
	}
	if c.Mode != "local" && c.Mode != "custom" {
		return old, nil, nil, errors.New("请选择有效的证书类型")
	}
	upload := c.CertPEM != "" || c.KeyPEM != ""
	if upload && (c.Mode != "custom" || len(c.CertPEM) > 128<<10 || len(c.KeyPEM) > 128<<10 || c.CertPEM == "" || c.KeyPEM == "") {
		return old, nil, nil, errors.New("请同时提供证书与私钥，每个文件不得超过 128 KiB")
	}
	next := old
	next.Config = c
	next.CertPEM = ""
	next.KeyPEM = ""
	next.Reissue = false
	var err error
	if c.Mode == "local" {
		if len(c.Hosts) == 0 {
			c.Hosts = suggested
		}
		c.Hosts = append(slices.Clone(c.Hosts), loopback...)
	}
	next.Hosts, err = canonical(c.Hosts)
	if err != nil {
		return old, nil, nil, err
	}
	if !c.Enabled && !upload && !c.Reissue {
		return next, nil, nil, nil
	}
	if c.Mode == "custom" {
		if c.Reissue {
			return old, nil, nil, errors.New("自定义证书不能自动签发")
		}
		if upload {
			next.Custom = material{c.CertPEM, c.KeyPEM}
		}
		cert, hosts, err := customCertificate(next.Custom, next.Hosts, now)
		if err != nil {
			return old, nil, nil, err
		}
		next.Hosts = hosts
		return next, cert, nil, nil
	}
	if next.CA == (material{}) {
		next.CA, err = issue(nil, nil, now)
		if err != nil {
			return old, nil, nil, errGenerate
		}
	}
	ca, err := pair(next.CA)
	if err != nil || !ca.Leaf.IsCA || ca.Leaf.CheckSignatureFrom(ca.Leaf) != nil || now.Before(ca.Leaf.NotBefore) || ca.Leaf.NotAfter.Before(now.Add(30*24*time.Hour)) {
		return old, nil, nil, errCA
	}
	cert, err := pair(next.Local)
	if c.Reissue || err != nil || cert.Leaf.NotAfter.Before(now.Add(30*24*time.Hour)) || now.Before(cert.Leaf.NotBefore) || !slices.Equal(names(cert.Leaf), next.Hosts) || cert.Leaf.CheckSignatureFrom(ca.Leaf) != nil {
		next.Local, err = issue(&ca, next.Hosts, now)
		if err != nil {
			return old, nil, nil, errGenerate
		}
		cert, err = pair(next.Local)
		if err != nil {
			return old, nil, nil, errGenerate
		}
	}
	return next, &cert, ca.Leaf.Raw, nil
}

func issue(ca *tls.Certificate, hosts []string, now time.Time) (material, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return material{}, err
	}
	template := &x509.Certificate{NotBefore: now.Add(-5 * time.Minute), BasicConstraintsValid: true}
	parent := template
	var signer any = key
	if ca == nil {
		template.Subject = pkix.Name{CommonName: "Face Recognition Server Local CA"}
		template.NotAfter = now.AddDate(10, 0, 0)
		template.IsCA = true
		template.MaxPathLenZero = true
		template.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign
	} else {
		parent = ca.Leaf
		signer = ca.PrivateKey
		template.NotAfter = now.Add(364 * 24 * time.Hour)
		if template.NotAfter.After(parent.NotAfter) {
			template.NotAfter = parent.NotAfter
		}
		template.Subject = pkix.Name{CommonName: "Face Recognition Server"}
		template.KeyUsage = x509.KeyUsageDigitalSignature
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		for _, name := range hosts {
			if ip := net.ParseIP(name); ip != nil {
				template.IPAddresses = append(template.IPAddresses, ip)
			} else {
				template.DNSNames = append(template.DNSNames, name)
			}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	if err != nil {
		return material{}, err
	}
	secret, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return material{}, err
	}
	return material{string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret}))}, nil
}

func names(cert *x509.Certificate) []string {
	out := []string{}
	for _, dns := range cert.DNSNames {
		if !strings.Contains(dns, "*") {
			out = append(out, strings.ToLower(dns))
		}
	}
	for _, ip := range cert.IPAddresses {
		out = append(out, ip.String())
	}
	return ordered(out)
}

// Check the supplied chain, not its trust on an arbitrary remote device. A
// TLS server commonly omits the root, so the last supplied cert ends the path.
func customCertificate(m material, hosts []string, now time.Time) (*tls.Certificate, []string, error) {
	cert, err := pair(m)
	if err != nil || cert.Leaf.IsCA || len(cert.Certificate) > 12 {
		return nil, nil, errCert
	}
	if cert.Leaf.KeyUsage != 0 && cert.Leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return nil, nil, errCert
	}
	if len(hosts) == 0 {
		hosts, err = canonical(names(cert.Leaf))
		if err != nil || len(hosts) == 0 {
			return nil, nil, errors.New("请填写与证书匹配的域名或 IP 地址")
		}
	}
	opts := x509.VerifyOptions{CurrentTime: now, Intermediates: x509.NewCertPool(), Roots: x509.NewCertPool()}
	last := cert.Leaf
	for _, raw := range cert.Certificate[1:] {
		parent, err := x509.ParseCertificate(raw)
		if err != nil || last.CheckSignatureFrom(parent) != nil {
			return nil, nil, errCert
		}
		opts.Intermediates.AddCert(parent)
		last = parent
	}
	opts.Roots.AddCert(last)
	if _, err := cert.Leaf.Verify(opts); err != nil {
		return nil, nil, errCert
	}
	for _, name := range hosts {
		if cert.Leaf.VerifyHostname(name) != nil {
			return nil, nil, errors.New("证书与所填域名或 IP 地址不匹配")
		}
	}
	return &cert, hosts, nil
}
