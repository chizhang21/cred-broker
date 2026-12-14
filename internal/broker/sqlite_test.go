package broker_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"cred-broker/internal/broker"
	"cred-broker/internal/filestore"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func testDB(t *testing.T, dir string) (broker.Store, *filestore.Store) {
	t.Helper()
	s, err := broker.OpenSQLite(t.Context(), filepath.Join(dir, "metadata"))
	check(t, err)
	fs, err := filestore.Open(filepath.Join(dir, "secrets"), filepath.Join(dir, "master"), true)
	check(t, err)
	s.Secrets = fs
	check(t, s.PinStorage(t.Context(), "file:"+fs.ID()))
	return s, fs
}
func login(t *testing.T, s broker.Store, sub string) string {
	t.Helper()
	ctx := t.Context()
	digest := []byte(broker.ID())
	check(t, s.CreateSession(ctx, "issuer", sub, digest, time.Now().Add(time.Hour)))
	uid, err := s.SessionUser(ctx, digest, "issuer")
	check(t, err)
	if _, err = s.SessionUser(ctx, digest, "other"); !errors.Is(err, broker.ErrDenied) {
		t.Fatal("cross issuer session")
	}
	check(t, s.Logout(ctx, digest))
	if _, err = s.SessionUser(ctx, digest, "issuer"); !errors.Is(err, broker.ErrDenied) {
		t.Fatal("session retained")
	}
	return uid
}
func testSetup(t *testing.T) (string, broker.Store, broker.Change) {
	t.Helper()
	dir := t.TempDir()
	k := make([]byte, 32)
	rand.Read(k)
	check(t, os.WriteFile(filepath.Join(dir, "master"), k, 0600))
	s, fs := testDB(t, dir)
	t.Cleanup(func() { s.Close(); fs.Close() })
	a := broker.Change{Actor: login(t, s, "alice"), Gateway: "gw", Key: "device", Target: "test"}
	if login(t, s, "alice") != a.Actor {
		t.Fatal("identity recreated")
	}
	p := broker.Provision{GatewayID: a.Gateway, ClientURI: "spiffe://test/gateway", RegistrarUserID: a.Actor, TargetID: a.Target, Backend: "single", Service: "tool", Mode: "Personal", DiscoveryEnabled: true}
	ctx := t.Context()
	check(t, s.Provision(ctx, p))
	check(t, s.Provision(ctx, p))
	p.Service = "other"
	if err := s.Provision(ctx, p); err == nil {
		t.Fatal("target overwritten")
	}
	check(t, s.Register(ctx, a, a.Actor, false))
	var err error
	a.Credential, err = s.Put(ctx, a, "work", "example-private-credential", 0)
	check(t, err)
	check(t, s.BindOperations(ctx, a, []string{"query", "fetch"}, false))
	check(t, s.BindDiscovery(ctx, a, false))
	return dir, s, a
}
func lookup(s broker.Store, ctx context.Context, op string) (string, error) {
	b := broker.Broker{Registry: s, Secrets: s.Secrets}
	d, err := b.Check(ctx, broker.Call{ClientURI: "spiffe://test/gateway", KeyID: "device", Backend: "single", Service: "tool", Discovery: op == "", Operation: op})
	return d.Bearer, err
}

func TestSQLiteProfileAndOwnership(t *testing.T) {
	dir, s, a := testSetup(t)
	ctx := t.Context()
	bob := login(t, s, "bob")
	if err := s.Register(ctx, broker.Change{Actor: bob, Gateway: "gw", Key: "bob"}, bob, false); !errors.Is(err, broker.ErrDenied) {
		t.Fatal(err)
	}
	b := a
	b.Actor = bob
	if err := s.BindOperations(ctx, b, []string{"wrong"}, false); !errors.Is(err, broker.ErrConflict) {
		t.Fatal("foreign key")
	}
	if err := s.BindOperations(ctx, a, []string{"fetch", "unknown"}, true); !errors.Is(err, broker.ErrConflict) {
		t.Fatal("partial commit")
	}
	if err := s.PinStorage(ctx, "openbao"); err == nil {
		t.Fatal("provider switched")
	}
	for _, op := range []string{"query", "fetch", ""} {
		got, err := lookup(s, ctx, op)
		check(t, err)
		if got != "example-private-credential" {
			t.Fatal("wrong credential")
		}
	}
	raw, err := s.Profile(ctx, a.Actor, `{"test":["query","fetch"],"other":["foreign"]}`)
	check(t, err)
	var me struct {
		UserID                                   string
		Bindings, DiscoveryBindings, Credentials []map[string]any
		Targets                                  []struct {
			DiscoveryEnabled bool
			Operations       []string
		}
	}
	check(t, json.Unmarshal(raw, &me))
	if me.UserID != a.Actor || len(me.Credentials) != 1 || len(me.Bindings) != 2 || len(me.DiscoveryBindings) != 1 || len(me.Targets) != 1 || !me.Targets[0].DiscoveryEnabled || len(me.Targets[0].Operations) != 2 || bytes.Contains(raw, []byte("foreign")) || bytes.Contains(raw, []byte("example-private")) {
		t.Fatal("profile contract")
	}
	raw, err = s.Profile(ctx, bob, `{"test":["query"]}`)
	check(t, err)
	if strings.Contains(string(raw), a.Credential) || strings.Contains(string(raw), "query") {
		t.Fatal("cross-account metadata")
	}
	check(t, s.Register(ctx, a, "", true))
	if _, err = lookup(s, ctx, "query"); !errors.Is(err, broker.ErrDenied) {
		t.Fatal("revoked key")
	}
	if err = s.Register(ctx, a, bob, false); !errors.Is(err, broker.ErrConflict) {
		t.Fatal("reused key")
	}
	data, err := os.ReadFile(filepath.Join(dir, "metadata", "broker.db"))
	check(t, err)
	if bytes.Contains(data, []byte("example-private-credential")) {
		t.Fatal("token in metadata")
	}
}

// Pause after Lookup selected an immutable ref, before reading its contents.
type pausedRead struct {
	broker.SecretStore
	selected, resume chan struct{}
}

func (p pausedRead) Read(ctx context.Context, ref string) (string, error) {
	close(p.selected)
	select {
	case <-p.resume:
		return p.SecretStore.Read(ctx, ref)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func TestSQLiteCheckAcrossCommit(t *testing.T) {
	const old, next = "example-private-credential", "rotated-credential"
	for _, action := range []string{"rotate", "rotate-and-clean", "disable", "unbind", "unbind-discovery", "revoke"} {
		t.Run(action, func(t *testing.T) {
			_, s, a := testSetup(t)
			ctx := t.Context()
			expect := func(stage, got string, err error, want string) {
				t.Helper()
				if got != want || (want == "" && !errors.Is(err, broker.ErrDenied)) || (want != "" && err != nil) {
					t.Fatalf("%s: unexpected credential or authorization decision", stage)
				}
			}
			op := "query"
			if action == "unbind-discovery" {
				op = ""
			}
			before, beforeErr := lookup(s, ctx, op)
			expect("before commit", before, beforeErr, old)

			paused := pausedRead{s.Secrets, make(chan struct{}), make(chan struct{})}
			pending := s
			pending.Secrets = paused
			done := make(chan struct{})
			var got string
			var err error
			go func() {
				got, err = lookup(pending, ctx, op)
				close(done)
			}()
			select {
			case <-paused.selected:
			case <-done:
				t.Fatal("check did not select the original binding")
			}

			inFlight := old
			after := map[string]string{"query": "", "fetch": "", "": ""}
			switch action {
			case "rotate", "rotate-and-clean":
				_, rotateErr := s.Put(ctx, a, "", next, 1)
				check(t, rotateErr)
				for key := range after {
					after[key] = next
				}
				if action == "rotate-and-clean" {
					if more, cleanErr := s.CleanOne(ctx); !more || cleanErr != nil {
						t.Fatal("old version was not retired")
					}
					inFlight = "" // No fallback from the selected ref to a different version.
				}
			case "disable":
				check(t, s.Disable(ctx, a, false))
			case "unbind":
				check(t, s.BindOperations(ctx, a, []string{op}, true))
				after["fetch"], after[""] = old, old
			case "unbind-discovery":
				check(t, s.BindDiscovery(ctx, a, true))
				after["query"], after["fetch"] = old, old
			case "revoke":
				check(t, s.Register(ctx, a, "", true))
			}
			// New checks must see the commit even while an old check is still in flight.
			for operation, want := range after {
				value, checkErr := lookup(s, ctx, operation)
				expect("after commit "+operation, value, checkErr, want)
			}
			close(paused.resume)
			<-done
			expect("in flight", got, err, inFlight)
		})
	}
}

// Hold both attempts between staging and publication. Otherwise a late
// contender can lose before staging, leaving no orphan for cleanup to test.
type stagedWrites struct {
	broker.SecretStore
	ready *sync.WaitGroup
}

func (w stagedWrites) Write(ctx context.Context, ref, value string) error {
	w.ready.Done()
	w.ready.Wait()
	return w.SecretStore.Write(ctx, ref, value)
}

func TestSQLiteConcurrentRotationAndRestart(t *testing.T) {
	dir, s, a := testSetup(t)
	ctx := t.Context()
	var wg sync.WaitGroup
	var ready sync.WaitGroup
	ready.Add(2)
	concurrent := s
	concurrent.Secrets = stagedWrites{s.Secrets, &ready}
	var result [2]error
	values := []string{"rotated-first", "rotated-second"}
	for i := range 2 {
		wg.Go(func() { _, result[i] = concurrent.Put(ctx, a, "", values[i], 1) })
	}
	wg.Wait()
	won := 0
	if result[0] != nil {
		won = 1
	}
	if result[won] != nil || !errors.Is(result[1-won], broker.ErrConflict) {
		t.Fatalf("rotation conflicts %v", result)
	}
	s.Close()
	check(t, s.Secrets.(*filestore.Store).Close())
	s, fs := testDB(t, dir)
	defer s.Close()
	defer fs.Close()
	got, err := lookup(s, ctx, "query")
	check(t, err)
	if got != values[won] {
		t.Fatal("lost committed version")
	}
	check(t, s.Disable(ctx, a, false))
	if _, err := lookup(s, ctx, "query"); !errors.Is(err, broker.ErrDenied) {
		t.Fatal("disabled call")
	}
	check(t, s.Disable(ctx, a, true))
	db, err := sql.Open("sqlite", filepath.Join(dir, "metadata", "broker.db"))
	check(t, err)
	defer db.Close()
	// Include the abandoned rotation candidate now, then fail the first commit
	// after destroying a file. The next cleanup must recognize its tombstone.
	_, err = db.Exec("UPDATE secret_objects SET cleanup_after=0; CREATE TRIGGER fail_delete BEFORE DELETE ON secret_objects BEGIN SELECT RAISE(ABORT,'rollback'); END;")
	check(t, err)
	if more, err := s.CleanOne(ctx); !more || err == nil {
		t.Fatal("rollback injection failed")
	}
	_, err = db.Exec("DROP TRIGGER fail_delete; UPDATE secret_objects SET cleanup_after=0")
	check(t, err)
	for i := 0; i < 4; i++ {
		more, err := s.CleanOne(ctx)
		check(t, err)
		if more != (i < 3) {
			t.Fatalf("unexpected cleanup cycle %d", i)
		}
	}
	raw, err := s.Profile(ctx, a.Actor, "{}")
	check(t, err)
	if !bytes.Contains(raw, []byte(`"status":"destroyed"`)) || !bytes.Contains(raw, []byte(`"bindings":[]`)) || !bytes.Contains(raw, []byte(`"discoveryBindings":[]`)) {
		t.Fatal("expected confirmed destruction")
	}
	var n int
	check(t, db.QueryRow("SELECT COUNT(*) FROM events WHERE action='rotate' AND decision='committed'").Scan(&n))
	if n != 1 {
		t.Fatal("rotation was not atomic with audit")
	}
}
