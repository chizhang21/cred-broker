package main

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalSetup(t *testing.T) {
	storageEnvironment(t)
	dir := t.TempDir()
	key := filepath.Join(dir, "master")
	t.Setenv("MASTER_KEY_FILE", key)
	cfg, err := storageSettings()
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareLocal(cfg, dir); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(key)
	if err != nil || len(first) != 32 {
		t.Fatal("missing ephemeral master")
	}
	password, tls, err := localLogin(dir)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := base64.RawURLEncoding.DecodeString(password); err != nil || len(decoded) != 32 || bytes.Equal(decoded, first) {
		t.Fatal("expected independent random login secret")
	}
	pem, err := os.ReadFile(filepath.Join(dir, "cert.pem"))
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) || bytes.Contains(pem, []byte("PRIVATE KEY")) {
		t.Fatal("invalid public certificate")
	}
	crt, err := x509.ParseCertificate(tls.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err = crt.Verify(x509.VerifyOptions{Roots: roots, DNSName: "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	if err := prepareLocal(cfg, dir); err != nil {
		t.Fatal(err)
	}
	next, _, err := localLogin(dir)
	if err != nil || next == password {
		t.Fatal("local login was not rotated")
	}
	data, err := os.ReadFile(filepath.Join(dir, "password"))
	if err != nil || strings.TrimSpace(string(data)) != next {
		t.Fatal("password file is stale")
	}
	if now, err := os.ReadFile(key); err != nil || !bytes.Equal(first, now) {
		t.Fatal("master changed on process restart")
	}
	if err := os.Mkdir(filepath.Join(cfg.dir, "metadata"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if prepareLocal(cfg, dir) == nil {
		t.Fatal("replaced a lost key for existing data")
	}
}

func TestNoImplicitLocalFallback(t *testing.T) {
	storageEnvironment(t)
	dir := t.TempDir()
	key := filepath.Join(dir, "managed")
	t.Setenv("MASTER_KEY_FILE", key)
	cfg, err := storageSettings()
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareLocal(cfg, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(key); !os.IsNotExist(err) {
		t.Fatal("generated a managed key")
	}
	t.Setenv("OIDC_ISSUER", "https://example.org")
	if prepareLocal(cfg, dir) == nil {
		t.Fatal("silently ignored OIDC settings")
	}
	t.Setenv("CRED_BROKER_MODE", "integrated")
	if printLocal("local-password") == nil {
		t.Fatal("password command available in integrated mode")
	}
}

func TestLocalProvision(t *testing.T) {
	storageEnvironment(t)
	t.Setenv("MASTER_KEY_FILE", filepath.Join(t.TempDir(), "master"))
	t.Setenv("CRED_BROKER_MODE", "local")
	ctx := t.Context()
	cfg, err := storageSettings()
	if err != nil {
		t.Fatal(err)
	}
	db, err := cfg.metadataStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	raw, err := os.ReadFile("../../examples/agentgateway/provision-local.json")
	if err != nil {
		t.Fatal(err)
	}
	spec := string(raw)
	if provision(ctx, strings.NewReader(spec)) == nil {
		t.Fatal("provision initialized an unclaimed SQLite database")
	}
	if err := db.SetupLocal(ctx); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"local", "standalone"} {
		t.Setenv("CRED_BROKER_MODE", mode)
		for _, bad := range []string{
			strings.Replace(spec, "keyId", "registrarUserId", 1),
			strings.Replace(spec, "k_123", " ", 1),
			strings.Replace(spec, `"keyId"`, `"registrarUserId":"user","keyId"`, 1),
			strings.Replace(spec, `"keyId"`, `"gatewayKey":"secret","keyId"`, 1),
		} {
			if provision(ctx, strings.NewReader(bad)) == nil {
				t.Fatal("invalid local registration accepted")
			}
		}
		if err := provision(ctx, strings.NewReader(spec)); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"", "oidc", "integrated"} {
		t.Setenv("CRED_BROKER_MODE", mode)
		if provision(ctx, strings.NewReader(spec)) == nil {
			t.Fatal("OIDC accepted local registration")
		}
	}
}
