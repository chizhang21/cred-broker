package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"cred-broker/internal/broker"
	"cred-broker/internal/openbao"
	"github.com/jackc/pgx/v5/pgxpool"
)

const pgURL = "postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable"
const baoURL = "http://127.0.0.1:8200/v1/"

// Only this lab bootstrap uses the ephemeral dev root. The service and all
// storage tests use the policy shipped with the deployment example.
func limitedToken(t *testing.T) string {
	t.Helper()
	policy, err := os.ReadFile("/lab/openbao.hcl")
	if err != nil {
		t.Fatal(err)
	}
	post := func(path string, body any, out any) {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), "POST", baoURL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Vault-Token", "lab-only")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode/100 != 2 {
			t.Fatalf("%s returned %d", path, res.StatusCode)
		}
		if out != nil {
			if err := json.NewDecoder(res.Body).Decode(out); err != nil {
				t.Fatal(err)
			}
		}
	}
	post("sys/policies/acl/cred-broker", map[string]string{"policy": string(policy)}, nil)
	var r struct {
		Auth struct {
			Token string `json:"client_token"`
		}
	}
	post("auth/token/create", map[string]any{"policies": []string{"cred-broker"}, "no_default_policy": true, "ttl": "5m"}, &r)
	if r.Auth.Token == "" {
		t.Fatal("missing scoped token")
	}
	return r.Auth.Token
}

func labStore(t *testing.T) broker.Store {
	t.Helper()
	s := emptyStore(t)
	runSchemaCommand(t, s, "init-db")
	seedRegistry(t, s)
	return s
}

func emptyStore(t *testing.T) broker.Store {
	t.Helper()
	if os.Getenv("BROKER_LAB") != "1" {
		t.Skip("run make integration")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for i := 0; i < 100; i++ {
		if pool.Ping(ctx) == nil {
			res, err := http.Get("http://127.0.0.1:8200/v1/sys/health")
			if err == nil {
				res.Body.Close()
				if res.StatusCode == 200 {
					break
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	schema := "lab_" + fmt.Sprintf("%d", time.Now().UnixNano())
	if _, err = pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	store, err := openbao.New(baoURL+"secret", limitedToken(t))
	if err != nil {
		t.Fatal(err)
	}
	return broker.Store{DB: db, Secrets: store}
}

func runSchemaCommand(t *testing.T, s broker.Store, name string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Getenv("BROKER_BIN"), name)
	cmd.Env = append(os.Environ(), "DATABASE_URL="+pgURL+"&search_path="+s.DB.Config().ConnConfig.RuntimeParams["search_path"])
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", name, err, out)
	}
}

func seedRegistry(t *testing.T, s broker.Store) {
	t.Helper()
	if _, err := s.DB.Exec(t.Context(), `
 INSERT INTO gateways VALUES ('lab','spiffe://lab/gateway'),('other','spiffe://lab/other');
 INSERT INTO targets VALUES ('t','lab','lab','private','Personal'),('public','lab','lab','public','None'),
 ('t2','lab','other','private','Personal'),('t3','other','lab','private','Personal');
 INSERT INTO registrars VALUES ('lab','issuer','alice');
 INSERT INTO users(issuer,subject) VALUES ('issuer','alice'),('issuer','bob');`); err != nil {
		t.Fatal(err)
	}
}

func user(t *testing.T, s broker.Store, subject string) string {
	t.Helper()
	var id string
	if err := s.DB.QueryRow(t.Context(), "SELECT id FROM users WHERE issuer='issuer' AND subject=$1", subject).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func provision(t *testing.T, s broker.Store, subject string) broker.Change {
	t.Helper()
	ctx := t.Context()
	a := broker.Change{Actor: user(t, s, subject), Gateway: "lab", Key: subject, Target: "t", Operation: "echo"}
	admin := a
	admin.Actor = user(t, s, "alice")
	if err := s.Register(ctx, admin, a.Actor, false); err != nil {
		t.Fatal(err)
	}
	id, err := s.Put(ctx, a, "primary", "fixture-"+subject, 0)
	if err != nil {
		t.Fatal(err)
	}
	a.Credential = id
	if err = s.Bind(ctx, a, false); err != nil {
		t.Fatal(err)
	}
	return a
}

type failingDestroy struct{ broker.SecretStore }

func (failingDestroy) Destroy(context.Context, string) error { return errors.New("simulated outage") }

func TestStorage(t *testing.T) {
	s := labStore(t)
	ctx := t.Context()
	a := provision(t, s, "alice")
	b := provision(t, s, "bob")
	if err := s.Register(ctx, a, a.Actor, false); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s.Register(ctx, b, a.Actor, false), broker.ErrDenied) {
		t.Fatal("unauthorized registrar")
	}
	if !errors.Is(s.Register(ctx, a, b.Actor, false), broker.ErrConflict) {
		t.Fatal("ownership changed")
	}
	for _, bad := range []broker.Change{
		{Actor: a.Actor, Gateway: "lab", Key: b.Key, Target: "t", Operation: "echo", Credential: a.Credential},
		{Actor: b.Actor, Gateway: "lab", Key: b.Key, Target: "t", Operation: "echo", Credential: a.Credential},
		{Actor: a.Actor, Gateway: "lab", Key: a.Key, Target: "t2", Operation: "echo", Credential: a.Credential},
	} {
		if !errors.Is(s.Bind(ctx, bad, false), broker.ErrConflict) {
			t.Fatal("invalid binding accepted")
		}
	}
	br := broker.Broker{Registry: s, Secrets: s.Secrets}
	c := broker.Call{ClientURI: "spiffe://lab/gateway", Backend: "lab", Service: "private", Operation: "echo", KeyID: "alice"}
	d, err := br.Check(ctx, c)
	if err != nil || d.Bearer != "fixture-alice" {
		t.Fatalf("initial: %v", err)
	}
	for _, field := range []string{"backend", "gateway", "operation"} {
		bad := c
		switch field {
		case "backend":
			bad.Backend = "other"
		case "gateway":
			bad.ClientURI = "spiffe://lab/other"
		case "operation":
			bad.Operation = "unbound"
		}
		if _, err = br.Check(ctx, bad); err == nil {
			t.Fatalf("accepted wrong %s", field)
		}
	}
	old, err := s.Lookup(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	won := make(chan string, 2)
	for _, v := range []string{"new-version-a", "new-version-b"} {
		wg.Go(func() {
			_, err := s.Put(ctx, a, "", v, 1)
			if err == nil {
				won <- v
			} else if !errors.Is(err, broker.ErrConflict) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	close(won)
	if len(won) != 1 {
		t.Fatal("rotation must have one winner")
	}
	winner := <-won
	d, err = br.Check(ctx, c)
	if err != nil || d.Bearer != winner {
		t.Fatal("new version not selected")
	}
	if _, err := s.DB.Exec(ctx, `UPDATE secret_objects SET cleanup_after=now() WHERE cleanup_after IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	drain := func() {
		t.Helper()
		for range 8 {
			more, err := s.CleanOne(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !more {
				return
			}
		}
		t.Fatal("cleanup did not finish")
	}
	drain()
	if _, err := s.Secrets.Read(ctx, old.Ref); err == nil {
		t.Fatal("old version still readable")
	}
	if d, err = br.Check(ctx, c); err != nil || d.Bearer != winner {
		t.Fatal("winner cleaned")
	}
	if err = s.Disable(ctx, a, false); err != nil {
		t.Fatal(err)
	}
	if _, err = br.Check(ctx, c); err == nil {
		t.Fatal("disabled credential accepted")
	}
	if err = s.Disable(ctx, a, true); err != nil {
		t.Fatal(err)
	}
	broken := s
	broken.Secrets = failingDestroy{s.Secrets}
	if _, err = broken.CleanOne(ctx); err == nil {
		t.Fatal("cleanup failure ignored")
	}
	if _, err = br.Check(ctx, c); err == nil {
		t.Fatal("deleted credential accepted")
	}
	var state string
	if err = s.DB.QueryRow(ctx, `SELECT status FROM credentials WHERE id=$1`, a.Credential).Scan(&state); err != nil || state != "deleting" {
		t.Fatal("premature destruction")
	}
	if _, err = s.DB.Exec(ctx, `UPDATE secret_objects SET cleanup_after=now() WHERE cleanup_after IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	drain()
	if err = s.DB.QueryRow(ctx, `SELECT status FROM credentials WHERE id=$1`, a.Credential).Scan(&state); err != nil || state != "destroyed" {
		t.Fatal("destruction not confirmed")
	}
	b.Actor = a.Actor
	if err = s.Register(ctx, b, "", true); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s.Register(ctx, b, a.Actor, false), broker.ErrConflict) {
		t.Fatal("revoked key reused")
	}
	c.KeyID = "bob"
	if _, err = br.Check(ctx, c); err == nil {
		t.Fatal("revoked key accepted")
	}
	for _, table := range []string{"credentials", "events", "secret_objects", "bindings", "discovery_bindings"} {
		var leaked bool
		if err = s.DB.QueryRow(ctx, "SELECT EXISTS(SELECT FROM "+table+" r WHERE row_to_json(r)::text ~ 'fixture-|new-version-')").Scan(&leaked); err != nil || leaked {
			t.Fatalf("secret scan %s: %v", table, err)
		}
	}
}

type failedWrite struct {
	broker.SecretStore
	saved bool
}

func (f failedWrite) Write(ctx context.Context, ref, value string) error {
	if f.saved {
		if err := f.SecretStore.Write(ctx, ref, value); err != nil {
			return err
		}
	}
	return errors.New("write did not return success")
}

func TestUncertainWrite(t *testing.T) {
	s := labStore(t)
	ctx := t.Context()
	a := provision(t, s, "alice")
	for _, saved := range []bool{false, true} {
		partial := s
		partial.Secrets = failedWrite{s.Secrets, saved}
		if _, err := partial.Put(ctx, a, "", "candidate", 1); err == nil {
			t.Fatal("published an uncertain write")
		}
		if _, err := s.DB.Exec(ctx, "UPDATE secret_objects SET cleanup_after=now() WHERE NOT published"); err != nil {
			t.Fatal(err)
		}
		if more, err := s.CleanOne(ctx); err != nil || !more {
			t.Fatalf("cleanup of unpublished write (saved=%t): %v", saved, err)
		}
	}
	br := broker.Broker{Registry: s, Secrets: s.Secrets}
	d, err := br.Check(ctx, broker.Call{ClientURI: "spiffe://lab/gateway", Backend: "lab", Service: "private", Operation: "echo", KeyID: "alice"})
	if err != nil || d.Bearer != "fixture-alice" {
		t.Fatal("prior version unavailable")
	}
}

func TestDiscoveryMigration(t *testing.T) {
	s := emptyStore(t)
	ctx := t.Context()
	execSQL := func(query string) {
		t.Helper()
		if _, err := s.DB.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	execSQL(broker.BaseSchema)
	// The pre-discovery release predates backend selection.
	execSQL("DROP TABLE broker_storage")
	seedRegistry(t, s)
	a := provision(t, s, "alice")
	// Even a tool with the literal name "tools/list" is only a call binding.
	a.Operation = "tools/list"
	if err := s.Bind(ctx, a, false); err != nil {
		t.Fatal(err)
	}
	runSchemaCommand(t, s, "migrate-discovery")
	if binding, err := s.StorageBinding(ctx); err != nil || binding != "openbao" {
		t.Fatal("legacy backend lost", err)
	}
	if err := s.PinStorage(ctx, "file:"+broker.ID()); err == nil {
		t.Fatal("legacy database accepted file storage")
	}
	br := broker.Broker{Registry: s, Secrets: s.Secrets}
	call := broker.Call{ClientURI: "spiffe://lab/gateway", Backend: "lab", Service: "private", KeyID: "alice", Operation: a.Operation}
	list := call
	list.Discovery, list.Operation = true, ""
	check := func(c broker.Call, want string) {
		t.Helper()
		d, err := br.Check(ctx, c)
		if d.Bearer != want || (want == "" && !errors.Is(err, broker.ErrDenied)) || (want != "" && err != nil) {
			t.Fatalf("unexpected decision for discovery=%t: %v", c.Discovery, err)
		}
	}
	check(call, "fixture-alice")
	check(list, "")
	a.Operation = ""
	rejectBind := func() {
		t.Helper()
		if !errors.Is(s.BindDiscovery(ctx, a, false), broker.ErrConflict) {
			t.Fatal("discovery binding accepted outside dedicated scope")
		}
	}
	rejectBind()
	execSQL("UPDATE targets SET discovery_enabled=true WHERE id='t'")
	rejectBind() // The same backend still contains the public target.
	execSQL("UPDATE targets SET backend='separate' WHERE id='public'")
	check(list, "")
	id, err := s.Put(ctx, broker.Change{Actor: a.Actor, Target: a.Target}, "catalog", "fixture-discovery", 0)
	if err != nil {
		t.Fatal(err)
	}
	a.Credential = id
	if err := s.BindDiscovery(ctx, a, false); err != nil {
		t.Fatal(err)
	}
	check(list, "fixture-discovery")
	check(call, "fixture-alice")
	execSQL("UPDATE targets SET backend='lab' WHERE id='public'")
	check(list, "")
	check(call, "fixture-alice")
	execSQL("UPDATE targets SET backend='separate' WHERE id='public'")
	execSQL("UPDATE targets SET discovery_enabled=false WHERE id='t'")
	check(list, "")
	if err := s.Disable(ctx, a, true); err != nil {
		t.Fatal(err)
	}
	var removed, audited bool
	if err := s.DB.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM discovery_bindings),
	 EXISTS(SELECT FROM events WHERE action='check_discovery' AND decision='allow' AND credential_id=$1 AND operation='')`, id).Scan(&removed, &audited); err != nil || !removed || !audited {
		t.Fatal("discovery deletion or audit failed")
	}
	check(call, "fixture-alice")
}
