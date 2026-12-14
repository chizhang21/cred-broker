package integration

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"cred-broker/internal/broker"
	"cred-broker/internal/openbao"
	"github.com/jackc/pgx/v5/pgxpool"
)

func recoveryDB(t *testing.T, role, passwordFile string) *pgxpool.Pool {
	t.Helper()
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig("postgres://127.0.0.1/postgres?sslmode=verify-full&sslrootcert=/lab/ca.crt")
	if err != nil {
		t.Fatal(err)
	}
	password, err := os.ReadFile(passwordFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.User = role
	cfg.ConnConfig.Password = strings.TrimSpace(string(password))
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var secure bool
	if err := db.QueryRow(ctx, "SELECT ssl AND current_user::text=$1 FROM pg_stat_ssl WHERE pid=pg_backend_pid()", role).Scan(&secure); err != nil || !secure {
		t.Fatalf("verified PostgreSQL TLS connection required for %s", role)
	}
	return db
}

// Each phase gets new PostgreSQL, OpenBao and test processes. Only the data
// directories (or their cold copy) persist. Bootstrap credentials stay outside.
func TestRecovery(t *testing.T) {
	phase := os.Getenv("RECOVERY_PHASE")
	if phase == "" {
		t.Skip("run bash hack/recovery.sh")
	}
	ctx := t.Context()
	if phase == "seed" {
		admin := recoveryDB(t, "postgres", "/lab/pg-password")
		grants, err := os.ReadFile("/lab/postgres-runtime.sql")
		if err != nil {
			t.Fatal(err)
		}
		// Read the generated password inside PostgreSQL so the probe never
		// embeds it in a query or prints it on a failed setup.
		if _, err := admin.Exec(ctx, broker.BaseSchema+"\n"+broker.DiscoverySchema+`
		 DO $$ BEGIN
		    EXECUTE format('CREATE ROLE cred_broker_runtime LOGIN PASSWORD %L',
		                   btrim(pg_read_file('/lab/runtime-password'), E'\n'));
		 END; $$;
		`+string(grants)); err != nil {
			t.Fatal("database bootstrap failed")
		}
		seedRegistry(t, broker.Store{DB: admin})
		if _, err := admin.Exec(ctx, `UPDATE targets SET backend='public-only' WHERE id='public';
		 UPDATE targets SET discovery_enabled=true WHERE id='t'`); err != nil {
			t.Fatal(err)
		}
	}
	db := recoveryDB(t, "cred_broker_runtime", "/lab/runtime-password")
	var limited bool
	if err := db.QueryRow(ctx, `SELECT pg_get_userbyid(relowner) <> current_user AND NOT has_table_privilege('events','SELECT')
		FROM pg_class WHERE oid='credentials'::regclass`).Scan(&limited); err != nil || !limited {
		t.Fatal("expected non-owner PostgreSQL role without audit read access")
	}
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(raw))
	const base = "https://127.0.0.1:8200/v1/secret"
	kv, err := openbao.New(base, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.Ready(ctx); err != nil {
		t.Fatal("OpenBao readiness failed with scoped ACL")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", base+"/metadata/outside-broker", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Vault-Token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatal("expected out-of-scope metadata access denied")
	}

	store := broker.Store{DB: db, Secrets: kv}
	br := broker.Broker{Registry: store, Secrets: kv}
	check := func(key, want string) {
		t.Helper()
		c := broker.Call{ClientURI: "spiffe://lab/gateway", Backend: "lab", Service: "private", KeyID: key, Operation: "echo", RequestID: phase}
		for range 2 {
			d, err := br.Check(ctx, c)
			if d.Bearer != want || (want == "" && !errors.Is(err, broker.ErrDenied)) || (want != "" && err != nil) {
				t.Fatalf("unexpected decision for %s in %s, discovery=%t", key, phase, c.Discovery)
			}
			c.Operation, c.Discovery = "", true
		}
	}
	switch phase {
	case "seed":
		for _, subject := range []string{"alice", "bob"} {
			a := provision(t, store, subject)
			a.Operation = ""
			if err := store.BindDiscovery(ctx, a, false); err != nil {
				t.Fatal(err)
			}
			check(subject, "fixture-"+subject)
		}
		t.Log("seed: TLS, PostgreSQL runtime role and scoped OpenBao ACL verified, two users with call and discovery bindings")
	case "restart":
		check("alice", "fixture-alice")
		check("bob", "fixture-bob")
		credential := func(subject string) broker.Change {
			t.Helper()
			a := broker.Change{Actor: user(t, store, subject)}
			if err := db.QueryRow(ctx, "SELECT id FROM credentials WHERE owner_id=$1", a.Actor).Scan(&a.Credential); err != nil {
				t.Fatal(err)
			}
			return a
		}
		if _, err := store.Put(ctx, credential("alice"), "", "fixture-rotated", 1); err != nil {
			t.Fatal(err)
		}
		if err := store.Disable(ctx, credential("bob"), true); err != nil {
			t.Fatal(err)
		}
		check("alice", "fixture-rotated")
		check("bob", "")
		if _, err := db.Exec(ctx, `INSERT INTO sessions(digest,user_id,expires)
			VALUES(sha256('fixture-session'::bytea),$1,now()+interval '1 hour')`, user(t, store, "alice")); err != nil {
			t.Fatal(err)
		}
		t.Log("restart: both bindings survived, rotation effective, deleted credential denied before cleanup")
	case "restore":
		// Invalidate sessions from the snapshot before resuming traffic.
		if tag, err := db.Exec(ctx, "DELETE FROM sessions"); err != nil || tag.RowsAffected() != 1 {
			t.Fatal("expected to invalidate the restored session")
		}
		admin := recoveryDB(t, "postgres", "/lab/pg-password")
		var allowed, rotations, deletions, pending, sessions int
		if err := admin.QueryRow(ctx, `SELECT count(*) FILTER(WHERE request_id='seed' AND decision='allow'),
			count(*) FILTER(WHERE action='rotate'), count(*) FILTER(WHERE action='delete'),
			(SELECT count(*) FROM secret_objects WHERE cleanup_after IS NOT NULL), (SELECT count(*) FROM sessions)
			FROM events`).Scan(&allowed, &rotations, &deletions, &pending, &sessions); err != nil || allowed != 4 || rotations != 1 || deletions != 1 || pending != 2 || sessions != 0 {
			t.Fatal("restored audit, cleanup queue or session count mismatch")
		}
		check("alice", "fixture-rotated")
		check("bob", "")
		for range pending {
			if more, err := store.CleanOne(ctx); err != nil || !more {
				t.Fatal("retired secret cleanup failed")
			}
		}
		var destroyed bool
		if err := db.QueryRow(ctx, `SELECT status='destroyed' AND (SELECT count(*) FROM secret_objects)=1
			FROM credentials WHERE owner_id=$1`, user(t, store, "bob")).Scan(&destroyed); err != nil || !destroyed {
			t.Fatal("restored queue did not finish destruction")
		}
		check("alice", "fixture-rotated")
		check("bob", "")
		t.Log("restore: sessions cleared, audit, rotation and revocation retained, both pending objects destroyed, current credential intact")
	default:
		t.Fatal("unknown recovery phase")
	}
}
