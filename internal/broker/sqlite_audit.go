package broker

import (
	"context"
	"errors"
	"strings"
	"sync"
)

const maxAuditRows = 64

// Share the cost of a durable commit between concurrent decisions. Collect
// only while waiting for SQLite's single connection, with no batching timer.
// No caller can receive its credential before the entire INSERT succeeds.
type sqliteAudit struct {
	mu   sync.Mutex
	next *auditBatch
}

type auditBatch struct {
	entries []auditEntry
	done    chan struct{}
	err     error
}

type auditEntry struct {
	ctx  context.Context
	args []any
}

func (s Store) recordSQLite(ctx context.Context, args []any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q := s.audit
	q.mu.Lock()
	b := q.next
	if b == nil || len(b.entries) == maxAuditRows {
		b = &auditBatch{done: make(chan struct{})}
		q.next = b
		go s.insertAudit(b)
	}
	b.entries = append(b.entries, auditEntry{ctx, args})
	q.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.done:
		if b.err != nil {
			return b.err
		}
		return ctx.Err()
	}
}

func (s Store) insertAudit(b *auditBatch) {
	defer close(b.done)
	// Each caller can independently time out, without cancelling another
	// caller's audit. Limit the shared write to the broker's own deadline.
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	conn, err := s.local.Conn(ctx)
	s.audit.mu.Lock()
	if s.audit.next == b {
		s.audit.next = nil
	}
	s.audit.mu.Unlock()
	if err != nil {
		b.err = err
		return
	}
	defer conn.Close()
	args := make([]any, 0, len(b.entries)*9)
	rows := 0
	for _, e := range b.entries {
		if e.ctx.Err() == nil {
			rows++
			args = append(args, e.args...)
		}
	}
	if rows == 0 {
		return
	}
	values := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?,?),", rows), ",")
	result, err := conn.ExecContext(ctx, insertCheck+values, args...)
	if err == nil {
		var n int64
		n, err = result.RowsAffected()
		if err == nil && n != int64(rows) {
			err = errors.New("incomplete audit")
		}
	}
	b.err = err
}
