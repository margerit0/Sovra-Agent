// Package testcert 只为回环测试生成短期证书，不读写磁盘。
package testcert

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"testing"
	"time"
)

type Authority struct {
	Roots *x509.CertPool
	root  *x509.Certificate
	key   ed25519.PrivateKey
}

func New(t testing.TB) *Authority {
	a := &Authority{Roots: x509.NewCertPool()}
	ca := a.Issue(t, "ca")
	a.root = ca.Leaf
	a.key = ca.PrivateKey.(ed25519.PrivateKey)
	a.Roots.AddCert(a.root)
	return a
}
func (a *Authority) Issue(t testing.TB, name string) tls.Certificate {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: new(big.Int).SetBytes(pub), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	parent, signer := a.root, a.key
	if parent == nil {
		c.BasicConstraintsValid = true
		c.IsCA = true
		c.KeyUsage |= x509.KeyUsageCertSign
		parent, signer = c, key
	} else if name != "" {
		c.DNSNames = []string{name}
		c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	} else {
		c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	raw, err := x509.CreateCertificate(rand.Reader, c, parent, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{raw}, PrivateKey: key, Leaf: leaf}
}
