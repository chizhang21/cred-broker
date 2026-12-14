package integration

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"cred-broker/internal/filestore"
)

// Only the first Pod may provision or populate the database. Every subsequent
// check uses a new OIDC session and an independent ExtMCP call.
func TestPersistentBroker(t *testing.T) {
	phase := os.Getenv("PERSISTENCE_PHASE")
	if phase != "seed" && phase != "verify" {
		t.Skip("run make okd-persistent")
	}
	waitOIDCStatus(t, "https://cred-broker-management:8443/readyz", 204)
	c := dexLogin(t, "https://127.0.0.2:5556/dex", "")
	actor := oidcMe(t, c, 200).UserID
	request := func(method, path, body string, want int) []byte {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, oidcBroker+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("X-Cred-Broker", "1")
		r.Header.Set("Content-Type", "application/json")
		res, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want || bytes.Contains(out, []byte("fixture-deployment")) {
			t.Fatalf("%s %s failed, status %d", method, path, res.StatusCode)
		}
		return out
	}
	if phase == "seed" {
		cmd := exec.CommandContext(t.Context(), "/work/broker", "provision")
		cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"gatewayId":"lab","clientURI":"spiffe://lab/gateway","registrarUserId":%q,"targetId":"t","backend":"lab","service":"private","mode":"Personal"}`, actor))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("provision failed: %s", out)
		}
		request("PUT", "/v1/gateways/lab/keys/alice", fmt.Sprintf(`{"ownerId":%q}`, actor), 204)
		data := request("POST", "/v1/credentials", `{"targetId":"t","name":"work","value":"fixture-deployment"}`, 201)
		var created struct{ CredentialID string }
		if json.Unmarshal(data, &created) != nil || created.CredentialID == "" {
			t.Fatal("missing credential")
		}
		request("PUT", "/v1/bindings/lab/alice/t/echo", fmt.Sprintf(`{"credentialId":%q}`, created.CredentialID), 204)
	}
	var profile struct {
		Bindings    []struct{ CredentialID, Operation string }
		Credentials []struct{ CredentialID, Status string }
	}
	if err := json.Unmarshal(request("GET", "/v1/me", "", 200), &profile); err != nil {
		t.Fatal(err)
	}
	if len(profile.Bindings) != 1 || len(profile.Credentials) != 1 || profile.Credentials[0].Status != "active" ||
		profile.Bindings[0].Operation != "echo" || profile.Bindings[0].CredentialID != profile.Credentials[0].CredentialID {
		t.Fatal("expected the original credential and binding")
	}
	checkDeployedRuntime(t)
	t.Logf("phase=%s uid=%d, OIDC profile, credential and binding verified", phase, os.Getuid())
}

// The helper runs with the original broker stopped, source mounted read-only
// and no master key. Only the newly restored SQLite database is modified.
func TestRestoreVolume(t *testing.T) {
	if os.Getenv("PERSISTENCE_PHASE") != "restore" {
		t.Skip("run make okd-persistent")
	}
	const dst = "/restore"
	for _, dir := range []string{"metadata", "secrets"} {
		path := filepath.Join(dst, dir)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		files, err := os.ReadDir(filepath.Join("/source", dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if !file.Type().IsRegular() {
				t.Fatal("unexpected object in data volume")
			}
			data, err := os.ReadFile(filepath.Join("/source", dir, file.Name()))
			if err != nil || bytes.Contains(data, []byte("fixture-deployment")) {
				t.Fatal("read failure or plaintext credential")
			}
			if err := os.WriteFile(filepath.Join(path, file.Name()), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	key := make([]byte, 32)
	rand.Read(key)
	if err := os.WriteFile("/work/incorrect", key, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/work/missing", "/work/incorrect"} {
		if vault, err := filestore.Open(dst+"/secrets", path, false); err == nil {
			vault.Close()
			t.Fatal("opened restored files without original key")
		}
	}
	db, err := sql.Open("sqlite", "file:/restore/metadata/broker.db?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatal("integrity check failed", err)
	}
	var fk, allowed int
	if err := db.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&fk); err != nil || fk != 0 {
		t.Fatal("foreign key check failed", err)
	}
	if err := db.QueryRow("SELECT count(*) FROM events WHERE action='check' AND decision='allow' AND key_id='alice'").Scan(&allowed); err != nil || allowed < 4 {
		t.Fatal("missing audit before restore", allowed, err)
	}
	result, err := db.Exec("DELETE FROM sessions")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		t.Fatal("no prior sessions cleared")
	}
	t.Logf("cold copy: integrity, foreign keys, %d allows, session removal, missing and incorrect key checks passed", allowed)
}
