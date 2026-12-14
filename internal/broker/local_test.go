package broker_test

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"cred-broker/internal/broker"
)

func localMetadata(t *testing.T, dir string) (broker.Store, *sql.DB) {
	t.Helper()
	s, err := broker.OpenSQLite(t.Context(), dir)
	check(t, err)
	t.Cleanup(s.Close)
	db, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	check(t, err)
	t.Cleanup(func() { db.Close() })
	return s, db
}

func TestLocalRestart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	key := make([]byte, 32)
	rand.Read(key)
	check(t, os.WriteFile(filepath.Join(dir, "master"), key, 0600))
	first, db := localMetadata(t, filepath.Join(dir, "metadata"))
	check(t, first.SetupLocal(ctx))
	first.Close()
	s, fs := testDB(t, dir)
	digest := []byte(broker.ID())
	check(t, s.CreateSession(ctx, broker.LocalIssuer, broker.LocalSubject, digest, time.Now().Add(time.Hour)))
	id, err := s.SessionUser(ctx, digest, broker.LocalIssuer)
	check(t, err)
	if len(id) != 36 {
		t.Fatal("expected an internal owner UUID")
	}
	a := broker.Change{Actor: id, Gateway: "local", Key: "local", Target: "search"}
	if !errors.Is(s.Register(ctx, a, id, false), broker.ErrDenied) {
		t.Fatal("owner has registrar permissions")
	}
	a.Credential, err = s.Put(ctx, a, "account", "local-fixture", 0)
	check(t, err)
	if !errors.Is(s.BindDiscovery(ctx, a, false), broker.ErrConflict) {
		t.Fatal("unexpected discovery permission")
	}
	a.Operation = "query"
	check(t, s.Bind(ctx, a, false))
	s.Close()
	check(t, fs.Close())

	s, fs = testDB(t, dir)
	defer s.Close()
	defer fs.Close()
	if s.CheckIntegrated(ctx) == nil {
		t.Fatal("local database accepted by OIDC")
	}
	check(t, s.SetupLocal(ctx))
	if _, err := s.SessionUser(ctx, digest, broker.LocalIssuer); !errors.Is(err, broker.ErrDenied) {
		t.Fatal("old session survived restart")
	}
	check(t, s.CreateSession(ctx, broker.LocalIssuer, broker.LocalSubject, digest, time.Now().Add(time.Hour)))
	if current, err := s.SessionUser(ctx, digest, broker.LocalIssuer); err != nil || current != id {
		t.Fatal("owner changed after restart")
	}
	b := broker.Broker{Registry: s, Secrets: fs}
	call := broker.Call{ClientURI: "urn:cred-broker:local", Backend: "local", Service: "search", KeyID: "local", Operation: "query"}
	if d, err := b.Check(ctx, call); err != nil || d.Bearer != "local-fixture" {
		t.Fatal("local binding or credential lost")
	}
	_, err = db.Exec("UPDATE gateway_keys SET active=false")
	check(t, err)
	check(t, s.SetupLocal(ctx))
	if d, err := b.Check(ctx, call); !errors.Is(err, broker.ErrDenied) || d.Bearer != "" {
		t.Fatal("revoked key was reactivated")
	}
	_, err = db.Exec("UPDATE users SET active=false")
	check(t, err)
	check(t, s.SetupLocal(ctx))
	if !errors.Is(s.CreateSession(ctx, broker.LocalIssuer, broker.LocalSubject, digest, time.Now().Add(time.Hour)), broker.ErrDenied) {
		t.Fatal("disabled local owner was reactivated")
	}
}

func TestLocalModeIsolation(t *testing.T) {
	ctx := t.Context()
	var postgres broker.Store
	check(t, postgres.CheckIntegrated(ctx))
	if postgres.SetupLocal(ctx) == nil {
		t.Fatal("local mode accepted PostgreSQL")
	}
	for name, seed := range map[string]string{
		"new OIDC":   "",
		"storage":    "INSERT INTO broker_storage VALUES(1,'openbao')",
		"gateway":    "INSERT INTO gateways VALUES('gateway','spiffe://lab/gateway')",
		"audit":      "INSERT INTO events(action,decision) VALUES('check','deny')",
		"incomplete": "INSERT INTO secret_objects(ref,credential_id,cleanup_after) VALUES('a','b',0)",
	} {
		t.Run(name, func(t *testing.T) {
			s, db := localMetadata(t, t.TempDir())
			if seed == "" {
				check(t, s.CheckIntegrated(ctx))
			} else {
				_, err := db.Exec(seed)
				check(t, err)
			}
			if s.SetupLocal(ctx) == nil {
				t.Fatal("local mode took ownership of an existing database")
			}
			check(t, s.CheckIntegrated(ctx))
		})
	}
	t.Run("legacy OIDC", func(t *testing.T) {
		s, _ := localMetadata(t, t.TempDir())
		digest := []byte(broker.ID())
		check(t, s.CreateSession(ctx, "issuer", "alice", digest, time.Now().Add(time.Hour)))
		if s.SetupLocal(ctx) == nil {
			t.Fatal("existing OIDC user accepted")
		}
		check(t, s.CheckIntegrated(ctx))
		check(t, s.CheckIntegrated(ctx))
		_, err := s.SessionUser(ctx, digest, "issuer")
		check(t, err)
	})
}

func TestLocalSetupRollbackAndDamagedState(t *testing.T) {
	ctx := t.Context()
	s, db := localMetadata(t, t.TempDir())
	_, err := db.Exec("CREATE TRIGGER fail BEFORE INSERT ON targets BEGIN SELECT RAISE(ABORT,'abort'); END")
	check(t, err)
	if s.SetupLocal(ctx) == nil {
		t.Fatal("initialization failure not propagated")
	}
	_, err = db.Exec("DROP TRIGGER fail")
	check(t, err)
	check(t, s.SetupLocal(ctx))
	_, err = db.Exec("PRAGMA application_id=0")
	check(t, err)
	if s.CheckIntegrated(ctx) == nil || s.SetupLocal(ctx) == nil {
		t.Fatal("lost marker accepted")
	}
	s, db = localMetadata(t, t.TempDir())
	check(t, s.SetupLocal(ctx))
	_, err = db.Exec("DELETE FROM gateway_keys; DELETE FROM users")
	check(t, err)
	if s.SetupLocal(ctx) == nil {
		t.Fatal("missing local owner accepted")
	}
}
