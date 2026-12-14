package broker

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestSQLiteAuditCommit(t *testing.T) {
	ctx := t.Context()
	s, err := OpenSQLite(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Hold the only connection to queue concurrent requests deterministically.
	for _, fail := range []bool{true, false} {
		if fail {
			_, err = s.local.Exec("CREATE TRIGGER reject BEFORE INSERT ON events WHEN NEW.request_id='3' BEGIN SELECT RAISE(ABORT,'rollback'); END;")
		} else {
			_, err = s.local.Exec("DROP TRIGGER reject")
		}
		if err != nil {
			t.Fatal(err)
		}
		conn, err := s.local.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		canceled, cancel := context.WithCancel(ctx)
		defer cancel()
		results := make([]chan error, 8)
		for i := range results {
			results[i] = make(chan error, 1)
			sendCtx := ctx
			if i == 0 {
				sendCtx = canceled
			}
			go func() { results[i] <- s.Record(sendCtx, Call{RequestID: fmt.Sprint(i)}, Selection{}, "allow") }()
		}
		deadline := time.Now().Add(time.Second)
		for {
			s.audit.mu.Lock()
			queued := s.audit.next != nil && len(s.audit.next.entries) == len(results)
			s.audit.mu.Unlock()
			if queued {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("requests did not queue")
			}
			time.Sleep(time.Millisecond)
		}
		cancel()
		if err := <-results[0]; err != context.Canceled {
			t.Fatal("cancelled request not released", err)
		}
		select {
		case <-results[1]:
			t.Fatal("returned before committing")
		default:
		}
		conn.Close()
		for _, r := range results[1:] {
			if err := <-r; (err != nil) != fail {
				t.Fatalf("rollback=%t got %v", fail, err)
			}
		}
		want := 7
		if fail {
			want = 0
		}
		var count, unique int
		if err := s.local.QueryRow("SELECT count(*),count(DISTINCT request_id) FROM events WHERE request_id!='0'").Scan(&count, &unique); err != nil || count != want || unique != want {
			t.Fatal("audit mismatch", count, unique, err)
		}
		if err := s.local.QueryRow("SELECT count(*) FROM events WHERE request_id='0'").Scan(&count); err != nil || count != 0 {
			t.Fatal("queued cancellation persisted")
		}
	}
}

func TestSQLiteAuditMultipleBatches(t *testing.T) {
	ctx := t.Context()
	s, err := OpenSQLite(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Even a trigger silently discarding an event must fail the check.
	if _, err := s.local.Exec("CREATE TRIGGER skip BEFORE INSERT ON events WHEN NEW.request_id='skipped' BEGIN SELECT RAISE(IGNORE); END;"); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(ctx, Call{RequestID: "skipped"}, Selection{}, "allow"); err == nil {
		t.Fatal("ignored event was accepted")
	}
	const n = maxAuditRows + 1
	results := make(chan error, n)
	for i := range n {
		go func() {
			id := fmt.Sprint(i)
			results <- s.Record(ctx, Call{RequestID: id, KeyID: "key" + id}, Selection{OwnerID: "user" + id}, "allow")
		}()
	}
	for range n {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	var matches int
	if err := s.local.QueryRow(`SELECT count(DISTINCT request_id) FROM events
    WHERE actor_id='user'||request_id AND key_id='key'||request_id AND decision='allow'`).Scan(&matches); err != nil || matches != n {
		t.Fatal("mismatched audit data", matches, err)
	}
}
