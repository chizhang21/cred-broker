package broker

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sys/unix"
)

// Store uses the same authorization and mutation statements for both drivers.
// PostgreSQL holds row locks. SQLite begins immediate transactions on one
// connection, so another writer cannot race a read/modify/write sequence.
type Store struct {
	DB        *pgxpool.Pool
	Secrets   SecretStore
	local     *sql.DB
	localPath string
	audit     *sqliteAudit
}

type pgExecutor interface {
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}
type sqlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}
type queries struct {
	pg    pgExecutor
	local sqlExecutor
}

func (s Store) queries() queries {
	if s.local != nil {
		return queries{local: s.local}
	}
	return queries{pg: s.DB}
}

func (q queries) row(ctx context.Context, query string, args ...any) pgx.Row {
	if q.local != nil {
		return q.local.QueryRowContext(ctx, query, args...)
	}
	return q.pg.QueryRow(ctx, query, args...)
}

func (q queries) exec(ctx context.Context, query string, args ...any) (int64, error) {
	if q.local != nil {
		r, err := q.local.ExecContext(ctx, query, args...)
		if err != nil {
			return 0, err
		}
		return r.RowsAffected()
	}
	r, err := q.pg.Exec(ctx, query, args...)
	return r.RowsAffected(), err
}

func (q queries) one(ctx context.Context, query string, args ...any) error {
	n, err := q.exec(ctx, query, args...)
	if err == nil && n != 1 {
		return ErrConflict
	}
	return err
}

func (s Store) transaction(ctx context.Context, fn func(queries) error) error {
	if s.local == nil {
		return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error { return fn(queries{pg: tx}) })
	}
	tx, err := s.local.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(queries{local: tx}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s Store) Ping(ctx context.Context) error {
	if s.local == nil {
		return s.DB.Ping(ctx)
	}
	if err := s.local.PingContext(ctx); err != nil {
		return err
	}
	// SQLite can still read bindings when it cannot commit an audit.
	// Check the volume without creating a journal on every probe.
	if err := unix.Access(s.localPath, unix.W_OK); err != nil {
		return err
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(s.localPath, &fs); err != nil {
		return err
	}
	if fs.Blocks > 0 && fs.Bavail == 0 {
		return unix.ENOSPC
	}
	return nil
}

func (s Store) Close() {
	if s.local != nil {
		s.local.Close()
	} else {
		s.DB.Close()
	}
}

func (s Store) postgresOnly(clause string) string {
	if s.local != nil {
		return ""
	}
	return clause
}

func (s Store) now() string {
	if s.local != nil {
		return "unixepoch()"
	}
	return "now()"
}

func (s Store) CreateSession(ctx context.Context, issuer, subject string, digest []byte, expires time.Time) error {
	return s.transaction(ctx, func(tx queries) error {
		var err error
		var expiry any = expires
		if s.local != nil {
			expiry = expires.Unix()
			_, err = tx.exec(ctx, `INSERT INTO users(id,issuer,subject) VALUES ($1,$2,$3)
       ON CONFLICT (issuer,subject) DO NOTHING`, ID(), issuer, subject)
		} else {
			// A second statement sees a concurrent first login after ON CONFLICT
			// waits for it. No permission to update identities is required.
			_, err = tx.exec(ctx, `INSERT INTO users(issuer,subject) VALUES ($1,$2)
       ON CONFLICT (issuer,subject) DO NOTHING`, issuer, subject)
		}
		if err != nil {
			return err
		}
		n, err := tx.exec(ctx, `INSERT INTO sessions(digest,user_id,expires)
     SELECT $3,id,$4 FROM users WHERE issuer=$1 AND subject=$2 AND active`, issuer, subject, digest, expiry)
		if err == nil && n != 1 {
			return ErrDenied
		}
		return err
	})
}

func (s Store) SessionUser(ctx context.Context, digest []byte, issuer string) (string, error) {
	var user string
	err := s.queries().row(ctx, `SELECT u.id FROM users u JOIN sessions s ON u.id=s.user_id
 WHERE u.active AND s.expires>`+s.now()+` AND s.digest=$1 AND u.issuer=$2`, digest, issuer).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrDenied
	}
	return user, err
}

func (s Store) Logout(ctx context.Context, digest []byte) error {
	_, err := s.queries().exec(ctx, "DELETE FROM sessions WHERE digest=$1", digest)
	return err
}
