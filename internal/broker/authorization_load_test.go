//go:build performance && linux

package broker_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"cred-broker/deploy"
	"cred-broker/internal/broker"
	"cred-broker/internal/filestore"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
)

const (
	accounts        = 100
	toolsPerAccount = 100
)

// The observer is only used between stages. The PostgreSQL runtime role cannot read audit rows.
func loadStore(t *testing.T, dir, backend string) (broker.Store, *sql.DB) {
	ctx := t.Context()
	master := filepath.Join(dir, "master")
	key := make([]byte, 32)
	rand.Read(key)
	check(t, os.WriteFile(master, key, 0600))
	var store broker.Store
	var observe *sql.DB
	var err error
	switch backend {
	case "sqlite":
		s, fs := testDB(t, dir)
		store = s
		t.Cleanup(func() { fs.Close() })
		observe, err = sql.Open("sqlite", filepath.Join(dir, "metadata", "broker.db"))
		check(t, err)
		t.Cleanup(func() { observe.Close() })
	case "postgres":
		const dsn = "@127.0.0.1:5432/load_lab?sslmode=disable"
		observe, err = sql.Open("pgx", "postgres://postgres"+dsn)
		check(t, err)
		t.Cleanup(func() { observe.Close() })
		_, err = observe.ExecContext(ctx, broker.BaseSchema+broker.DiscoverySchema+`
CREATE ROLE cred_broker_runtime LOGIN;
INSERT INTO gateways VALUES ('lab','spiffe://load/gateway');
INSERT INTO targets VALUES ('tools','lab','backend','service','Personal',false);
INSERT INTO registrars VALUES ('lab','issuer','user-0');`+deploy.RuntimeGrants)
		check(t, err)
		store.DB, err = pgxpool.New(ctx, "postgres://cred_broker_runtime"+dsn)
		check(t, err)
		fs, err := filestore.Open(filepath.Join(dir, "secrets"), master, true)
		check(t, err)
		t.Cleanup(func() { fs.Close() })
		store.Secrets = fs
		check(t, store.PinStorage(ctx, "file:"+fs.ID()))
	default:
		t.Fatal("use hack/performance.sh")
	}
	t.Cleanup(store.Close)
	return store, observe
}

type account struct {
	broker.Change
	value string
}

func loadAccounts(t *testing.T, s broker.Store, ops []string) []account {
	ctx := t.Context()
	users := make([]account, accounts)
	var registrar string
	for i := range users {
		owner := login(t, s, fmt.Sprintf("user-%d", i))
		if i == 0 {
			registrar = owner
			if s.DB == nil {
				check(t, s.Provision(ctx, broker.Provision{
					GatewayID: "lab", ClientURI: "spiffe://load/gateway", RegistrarUserID: registrar,
					TargetID: "tools", Backend: "backend", Service: "service", Mode: "Personal",
				}))
			}
		}
		a := broker.Change{Actor: registrar, Gateway: "lab", Key: fmt.Sprintf("key-%d", i), Target: "tools"}
		check(t, s.Register(ctx, a, owner, false))
		a.Actor = owner
		token := "fixture-" + broker.ID()
		var err error
		a.Credential, err = s.Put(ctx, a, "load", token, 0)
		check(t, err)
		check(t, s.BindOperations(ctx, a, ops, false))
		users[i] = account{a, token}
	}
	return users
}

// One timer per worker. Stage timings include waiting for database connections and file locks.
type timer struct {
	broker.Registry
	broker.SecretStore
	lookup, read, audit time.Duration
	samples             []time.Duration
	accepted, denied    []string
	expired             bool
	failed              int
}

func (p *timer) Lookup(ctx context.Context, c broker.Call) (broker.Selection, error) {
	start := time.Now()
	s, err := p.Registry.Lookup(ctx, c)
	p.lookup += time.Since(start)
	return s, err
}

func (p *timer) Read(ctx context.Context, ref string) (string, error) {
	start := time.Now()
	v, err := p.SecretStore.Read(ctx, ref)
	p.read += time.Since(start)
	return v, err
}

func (p *timer) Record(ctx context.Context, c broker.Call, s broker.Selection, reason string) error {
	start := time.Now()
	err := p.Registry.Record(ctx, c, s, reason)
	p.audit += time.Since(start)
	p.expired = errors.Is(ctx.Err(), context.DeadlineExceeded)
	return err
}

func callFor(a account, op string) broker.Call {
	return broker.Call{ClientURI: "spiffe://load/gateway", Backend: "backend", Service: "service", KeyID: a.Key, Operation: op, RequestID: broker.ID()}
}

func loadStage(t *testing.T, s broker.Store, db *sql.DB, users []account, ops []string, stage, workers int, duration time.Duration) int64 {
	prefix := strconv.Itoa(stage)
	ctx := t.Context()
	metrics := make([]timer, workers)
	var wg, ready sync.WaitGroup
	ready.Add(workers)
	start := make(chan struct{})
	var until time.Time
	for w := range workers {
		wg.Go(func() {
			p := &metrics[w]
			p.Registry, p.SecretStore = s, s.Secrets
			b := broker.Broker{Registry: p, Secrets: p}
			ready.Done()
			<-start
			// Coprime permutation of the 10,000 (key, operation) pairs.
			for n := w; time.Now().Before(until); n += workers {
				j := (n * 7919) % (len(users) * len(ops))
				u := users[j%len(users)]
				call := callFor(u, ops[j/len(users)])
				call.RequestID = prefix + call.RequestID[1:]
				p.expired = false
				begin := time.Now()
				d, err := b.Check(ctx, call)
				p.samples = append(p.samples, time.Since(begin))
				if p.expired && errors.Is(err, broker.ErrDenied) && d.Bearer == "" {
					p.denied = append(p.denied, call.RequestID)
				} else if err != nil || d.Bearer != u.value {
					p.failed++
				} else {
					p.accepted = append(p.accepted, call.RequestID)
				}
			}
		})
	}
	ready.Wait()
	begin := time.Now()
	until = begin.Add(duration)
	close(start)
	wg.Wait()
	elapsed := time.Since(begin)
	var total timer
	var timeouts int
	for _, m := range metrics {
		total.samples = append(total.samples, m.samples...)
		total.lookup += m.lookup
		total.read += m.read
		total.audit += m.audit
		timeouts += len(m.denied)
		total.failed += m.failed
	}
	samples := total.samples
	n := len(samples)
	if n == 0 {
		t.Fatal("empty sample")
	}
	slices.Sort(samples)
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	avg := func(d time.Duration) float64 { return ms(d) / float64(n) }
	successes := n - total.failed - timeouts
	t.Logf("workers=%d attempts=%d timeouts=%d unexpected=%d good/s=%.1f p95_ms=%.3f p99_ms=%.3f mean_ms(lookup,read,audit)=%.3f,%.3f,%.3f",
		workers, n, timeouts, total.failed, float64(successes)/elapsed.Seconds(),
		ms(samples[(n*95-1)/100]), ms(samples[(n*99-1)/100]), avg(total.lookup), avg(total.read), avg(total.audit))
	if total.failed != 0 {
		t.Error("unexpected denials or bearer mismatches")
	}
	if successes == 0 {
		t.Error("no successful authorizations")
	}
	return checkAudits(t, db, prefix, metrics, successes)
}

// Audits can commit at the cancellation boundary. Check request IDs, not just totals.
func checkAudits(t *testing.T, db *sql.DB, prefix string, metrics []timer, successes int) int64 {
	expected := make(map[string]bool, successes)
	for _, m := range metrics {
		for _, id := range m.accepted {
			expected[id] = true
		}
		for _, id := range m.denied {
			expected[id] = false
		}
	}
	rows, err := db.QueryContext(t.Context(), "SELECT request_id FROM events WHERE action='check' AND decision='allow' AND request_id LIKE $1", prefix+"%")
	check(t, err)
	defer rows.Close()
	var afterTimeout, matched int
	for rows.Next() {
		var id string
		check(t, rows.Scan(&id))
		ok, issued := expected[id]
		if !issued {
			t.Fatal("unexpected or duplicate audit")
		}
		delete(expected, id)
		if ok {
			matched++
		} else {
			afterTimeout++
		}
	}
	check(t, rows.Err())
	if matched != successes {
		t.Error("successful authorization missing audit")
	}
	t.Logf("matched_successes=%d allowed_audits_for_timeouts=%d", matched, afterTimeout)
	return int64(matched + afterTimeout)
}

// Rotate or delete every credential. A marker must exist and the retired value must be unreadable.
func retire(t *testing.T, s broker.Store, dir string, users []account, version int64, remove bool) {
	ctx := t.Context()
	var refs []string
	for i, a := range users {
		old, err := s.Lookup(ctx, callFor(a, "op-0"))
		check(t, err)
		refs = append(refs, old.Ref)
		if remove {
			check(t, s.Disable(ctx, a.Change, true))
		} else {
			users[i].value = "fixture-" + broker.ID()
			_, err := s.Put(ctx, a.Change, "", users[i].value, version)
			check(t, err)
		}
	}
	for i := 0; i <= len(refs); i++ {
		more, err := s.CleanOne(ctx)
		check(t, err)
		if more != (i < len(refs)) {
			t.Fatal("unexpected cleanup queue")
		}
	}
	for _, ref := range refs {
		_, err := os.Stat(filepath.Join(dir, "secrets", ref))
		check(t, err)
		if _, err = s.Secrets.Read(ctx, ref); !errors.Is(err, broker.ErrAbsent) {
			t.Fatal("retired secret readable or corrupt")
		}
	}
}

func snapshot(t *testing.T, dir string, active, retired int, checks int64, db *sql.DB) {
	observe := func(query string) int64 {
		var n int64
		check(t, db.QueryRowContext(t.Context(), query).Scan(&n))
		return n
	}
	objects := observe("SELECT count(*) FROM secret_objects")
	if objects != int64(active) || observe("SELECT count(*) FROM bindings") != int64(active*toolsPerAccount) {
		t.Fatal("unexpected binding or live object count")
	}
	allows := observe("SELECT count(*) FROM events WHERE action='check' AND decision='allow'")
	if allows != checks {
		t.Errorf("expected %d audited checks, got %d", checks, allows)
	}
	var metadata int64
	if os.Getenv("PERF_BACKEND") == "sqlite" {
		info, err := os.Stat(filepath.Join(dir, "metadata", "broker.db"))
		check(t, err)
		metadata = info.Size()
	} else {
		metadata = observe("SELECT pg_table_size('events')")
	}
	files, err := os.ReadDir(filepath.Join(dir, "secrets"))
	check(t, err)
	if len(files) != 1+active+retired {
		t.Fatal("unexpected file count")
	}
	var blocks int64
	for _, file := range files {
		info, err := file.Info()
		check(t, err)
		blocks += info.Sys().(*syscall.Stat_t).Blocks
	}
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	fds, err := os.ReadDir("/proc/self/fd")
	check(t, err)
	data, err := os.ReadFile("/proc/self/statm")
	check(t, err)
	var pages, rss int64
	_, err = fmt.Sscan(string(data), &pages, &rss)
	check(t, err)
	t.Logf("audited=%d db_or_events_KiB=%d live=%d markers=%d secret_files_KiB=%d heap_KiB=%d rss_KiB=%d fd=%d",
		allows, metadata/1024, active, retired, blocks/2, stats.HeapAlloc/1024, rss*int64(os.Getpagesize())/1024, len(fds)-1)
}

func TestAuthorizationLoad(t *testing.T) {
	backend := os.Getenv("PERF_BACKEND")
	if backend == "" {
		t.Skip("use hack/performance.sh to start an isolated load lab")
	}
	seconds, err := strconv.Atoi(os.Getenv("PERF_SECONDS"))
	check(t, err)
	if seconds < 1 || seconds > 99 {
		t.Fatal("invalid stage duration")
	}
	dir := t.TempDir()
	s, observe := loadStore(t, dir, backend)
	ops := make([]string, toolsPerAccount)
	for i := range ops {
		ops[i] = fmt.Sprintf("op-%d", i)
	}
	users := loadAccounts(t, s, ops)
	t.Logf("backend=%s seconds=%d cpu=%d go=%s", backend, seconds, runtime.GOMAXPROCS(0), runtime.Version())
	var fs syscall.Statfs_t
	check(t, syscall.Statfs(dir, &fs))
	t.Logf("filesystem_type=%#x block_bytes=%d", fs.Type, fs.Bsize)
	var checks int64
	snapshot(t, dir, accounts, 0, checks, observe)
	stages := []int{10, 50, 100, 100}
	for i, workers := range stages {
		checks += loadStage(t, s, observe, users, ops, i, workers, time.Duration(seconds)*time.Second)
		retire(t, s, dir, users, int64(i+1), false)
		snapshot(t, dir, accounts, (i+1)*accounts, checks, observe)
	}
	retire(t, s, dir, users, 0, true)
	snapshot(t, dir, 0, (len(stages)+1)*accounts, checks, observe)
}
