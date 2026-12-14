package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// A Pod-scoped tmpfs, separate from the data volume. Only the local mode
// creates ephemeral keys. Integrated installations always use supplied keys.
const localDir = "/run/cred-broker"

func printLocal(command string) error {
	if os.Getenv("CRED_BROKER_MODE") != "standalone" {
		return errors.New("local login is disabled")
	}
	file := "password"
	if command == "local-cert" {
		file = "cert.pem"
	}
	b, err := os.ReadFile(filepath.Join(localDir, file))
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(b)
	return err
}

func prepareLocal(cfg storageConfig, runDir string) error {
	if cfg.metadata != "sqlite" || cfg.secrets != "file" {
		return errors.New("standalone mode requires sqlite and file storage")
	}
	for _, name := range []string{"OIDC_ISSUER", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET", "OIDC_REDIRECT_URL", "TLS_CERT", "TLS_KEY", "GATEWAY_CA"} {
		if _, set := os.LookupEnv(name); set {
			return errors.New("OIDC and gateway settings require integrated mode")
		}
	}
	// An explicitly supplied or persistent master key must already exist.
	path := filepath.Join(runDir, "master")
	if os.Getenv("MASTER_KEY_FILE") != path {
		return nil
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := checkFreshData(cfg.dir); err != nil {
		return err
	}
	var key [32]byte
	rand.Read(key[:])
	defer clear(key[:])
	return os.WriteFile(path, key[:], 0600)
}

// A fresh login secret and HTTPS certificate are valid for this process only.
// The public certificate can be copied via kubectl exec for verified requests.
func localLogin(dir string) (string, *tls.Config, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", nil, err
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()),
		NotBefore:    now.Add(-time.Minute), NotAfter: now.AddDate(1, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{"localhost"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		return "", nil, err
	}
	var raw [32]byte
	rand.Read(raw[:])
	password := base64.RawURLEncoding.EncodeToString(raw[:])
	if err = os.WriteFile(filepath.Join(dir, "password"), []byte(password+"\n"), 0600); err != nil {
		return "", nil, err
	}
	if err = os.WriteFile(filepath.Join(dir, "cert.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		return "", nil, err
	}
	return password, &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS13,
	}, nil
}
