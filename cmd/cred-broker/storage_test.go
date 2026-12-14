package main

import (
	"crypto/rand"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cred-broker/internal/broker"
)

func storageEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{"METADATA_BACKEND", "SECRETS_BACKEND", "MASTER_KEY_FILE", "BAO_KV_URL", "BAO_TOKEN", "BAO_TOKEN_FILE", "DATABASE_URL"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DATA_DIR", t.TempDir())
}

func TestStorageSelection(t *testing.T) {
	storageEnvironment(t)
	if _, err := storageSettings(); err == nil {
		t.Fatal("missing master key")
	}
	t.Setenv("DATABASE_URL", "postgres://localhost/broker")
	t.Setenv("BAO_KV_URL", "https://example.org/v1/secret")
	t.Setenv("BAO_TOKEN_FILE", "/bao/token")
	c, err := storageSettings()
	if err != nil || c.metadata != "postgres" || c.secrets != "openbao" {
		t.Fatal("legacy backend changed", err)
	}
	for k, v := range map[string]string{"DATABASE_URL": "", "METADATA_BACKEND": "sqlite", "SECRETS_BACKEND": "file", "MASTER_KEY_FILE": "master"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := storageSettings(); err == nil {
				t.Fatal("accepted conflicting or empty settings")
			}
		})
	}
}

func TestStorageBootstrapAndRestore(t *testing.T) {
	storageEnvironment(t)
	ctx := t.Context()
	key := filepath.Join(t.TempDir(), "master")
	raw := make([]byte, 32)
	rand.Read(raw)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(key, raw, 0600))
	t.Setenv("MASTER_KEY_FILE", key)
	c, err := storageSettings()
	must(err)
	if c.metadata != "sqlite" || c.secrets != "file" {
		t.Fatal("unexpected defaults")
	}
	db, err := c.metadataStore(ctx)
	must(err)
	vault, closeVault, err := c.openSecrets(ctx, db)
	must(err)
	digest := make([]byte, 32)
	rand.Read(digest)
	must(db.CreateSession(ctx, "issuer", "alice", digest, time.Now().Add(time.Hour)))
	actor, err := db.SessionUser(ctx, digest, "issuer")
	must(err)
	spec := `{"gatewayId":"g","targetId":"t","backend":"b","service":"s","mode":"Personal","clientURI":"spiffe://test/gateway","registrarUserId":"` + actor + `"}`
	for _, bad := range []string{spec + "{}", spec + strings.Repeat(" ", 8192), strings.Replace(spec, actor, "unknown", 1), strings.TrimSuffix(strings.Replace(spec, "Personal", "None", 1), "}") + `,"discoveryEnabled":true}`} {
		if err := provision(ctx, strings.NewReader(bad)); err == nil {
			t.Fatal("accepted invalid provisioning request")
		}
	}
	must(provision(ctx, strings.NewReader(spec)))
	must(provision(ctx, strings.NewReader(spec)))
	db.Secrets = vault
	a := broker.Change{Actor: actor, Gateway: "g", Key: "device", Target: "t", Operation: "echo"}
	must(db.Register(ctx, a, actor, false))
	a.Credential, err = db.Put(ctx, a, "first", "fixture-token", 0)
	must(err)
	must(db.Bind(ctx, a, false))
	closeVault()
	db.Close()
	restored := storageConfig{"sqlite", "file", filepath.Join(t.TempDir(), "restored")}
	must(os.CopyFS(restored.dir, os.DirFS(c.dir)))
	dupe, err := restored.metadataStore(ctx)
	must(err)
	vault, closeVault, err = restored.openSecrets(ctx, dupe)
	must(err)
	got, err := dupe.SessionUser(ctx, digest, "issuer")
	if err != nil || got != actor {
		t.Fatal("user missing after restore", err)
	}
	must(dupe.Logout(ctx, digest))
	br := broker.Broker{Registry: dupe, Secrets: vault}
	d, err := br.Check(ctx, broker.Call{ClientURI: "spiffe://test/gateway", KeyID: "device", Backend: "b", Service: "s", Operation: "echo"})
	must(err)
	if d.Bearer != "fixture-token" {
		t.Fatal("restored binding or encrypted key missing")
	}
	closeVault()
	for _, change := range []string{"wrong master", "missing manifest"} {
		if change == "wrong master" {
			must(os.WriteFile(key, make([]byte, 32), 0600))
		} else {
			must(os.WriteFile(key, raw, 0600))
			must(os.Remove(filepath.Join(restored.dir, "secrets", "manifest")))
		}
		if _, closeNew, err := restored.openSecrets(ctx, dupe); err == nil {
			closeNew()
			t.Fatal("started with", change)
		}
	}
	dupe.Close()
	path := filepath.Join(c.dir, "metadata", "broker.db")
	conn, err := sql.Open("sqlite", path)
	must(err)
	_, err = conn.Exec("DROP TABLE discovery_bindings")
	must(err)
	must(conn.Close())
	if unexpected, err := c.metadataStore(ctx); err == nil {
		unexpected.Close()
		t.Fatal("incomplete schema")
	}
	must(os.Remove(path))
	if unexpected, err := c.metadataStore(ctx); err == nil {
		unexpected.Close()
		t.Fatal("recreated database")
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("orphaned files must be left intact")
	}
}

func TestPinOpenBaoMount(t *testing.T) {
	storageEnvironment(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/secret/metadata/") {
			w.WriteHeader(403)
			return
		}
		w.WriteHeader(404)
		w.Write([]byte(`{"errors":[]}`))
	}))
	defer srv.Close()
	t.Setenv("BAO_KV_URL", srv.URL+"/v1/incorrect")
	t.Setenv("BAO_TOKEN", "unit-test")
	c, err := storageSettings()
	if err != nil {
		t.Fatal(err)
	}
	db, err := c.metadataStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, err = c.openSecrets(t.Context(), db); err == nil {
		t.Fatal("pinned unavailable mount")
	}
	t.Setenv("BAO_KV_URL", srv.URL+"/v1/secret")
	if _, _, err = c.openSecrets(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BAO_KV_URL", srv.URL+"/v1/another")
	if _, _, err = c.openSecrets(t.Context(), db); err == nil {
		t.Fatal("adopted foreign mount")
	}
}
