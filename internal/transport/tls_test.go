package transport

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"testing"
	"time"
)

func TestServerTLSRoles(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, kind string, data []byte) string {
		path := dir + "/" + name
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	crt := write("tls.crt", "CERTIFICATE", der)
	priv := write("tls.key", "PRIVATE KEY", raw)
	management, err := ServerTLS(crt, priv, "")
	if err != nil || management.MinVersion != tls.VersionTLS13 || management.ClientAuth != tls.NoClientCert {
		t.Fatal("management TLS", err)
	}
	gateway, err := ServerTLS(crt, priv, crt)
	if err != nil || gateway.MinVersion != tls.VersionTLS13 || gateway.ClientAuth != tls.RequireAndVerifyClientCert || gateway.ClientCAs == nil {
		t.Fatal("gateway mTLS", err)
	}
	for _, ca := range []string{"", dir + "/ca.crt"} {
		if _, err := GatewayTLS(crt, priv, ca, false); err == nil {
			t.Fatal("OIDC deployment started without a gateway CA")
		}
		pending, err := GatewayTLS(crt, priv, ca, true)
		if err != nil {
			t.Fatal(err)
		}
		if cfg, err := pending.GetConfigForClient(nil); err == nil || cfg != nil {
			t.Fatal("gateway accepted without a client CA")
		}
		if ca == "" {
			continue
		}
		write("ca.crt", "CERTIFICATE", der)
		if cfg, err := pending.GetConfigForClient(nil); err != nil || cfg.ClientAuth != tls.RequireAndVerifyClientCert || cfg.ClientCAs == nil {
			t.Fatal("gateway did not load the mounted CA")
		}
		write("ca.crt", "PRIVATE KEY", raw)
		if cfg, err := pending.GetConfigForClient(nil); err == nil || cfg != nil {
			t.Fatal("gateway kept accepting an invalidated CA")
		}
	}
	for _, ca := range []string{dir + "/missing", priv} {
		if cfg, err := ServerTLS(crt, priv, ca); err == nil || cfg != nil {
			t.Fatal("invalid client CA disabled verification")
		}
	}
	if cfg, err := ServerTLS(crt, crt, ""); err == nil || cfg != nil {
		t.Fatal("invalid server key accepted")
	}
}
