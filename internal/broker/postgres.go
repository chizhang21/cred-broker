package broker

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

//go:embed schema.sql
var BaseSchema string

//go:embed discovery.sql
var DiscoverySchema string

func (s Store) Lookup(ctx context.Context, c Call) (Selection, error) {
	var out Selection
	// One statement gives a single read snapshot. Composite foreign keys also
	// enforce the gateway, owner and target at binding creation.
	err := s.queries().row(ctx, `
 SELECT g.id,coalesce(t.id,''),coalesce(t.mode,''),coalesce(CAST(u.id AS text),''),
        coalesce(CAST(v.id AS text),''),coalesce(CAST(v.ref AS text),''),dt.id IS NOT NULL
 FROM gateways g
 LEFT JOIN targets t ON t.gateway_id=g.id AND t.backend=$2 AND t.service=$3
 LEFT JOIN gateway_keys k ON k.gateway_id=g.id AND k.key_id=$4 AND k.active
 LEFT JOIN users u ON u.id=k.owner_id AND u.active
 LEFT JOIN bindings b ON NOT $6 AND b.gateway_id=g.id AND b.key_id=k.key_id AND b.owner_id=u.id
     AND b.target_id=t.id AND b.operation=$5
 LEFT JOIN discovery_targets dt ON $6 AND dt.id=t.id
 LEFT JOIN discovery_bindings d ON d.gateway_id=g.id AND d.key_id=k.key_id AND d.owner_id=u.id
     AND d.target_id=dt.id
 LEFT JOIN credentials v ON v.id=CASE WHEN $6 THEN d.credential_id ELSE b.credential_id END AND v.owner_id=u.id
     AND v.target_id=t.id AND v.status='active'
 WHERE g.client_uri=$1`, c.ClientURI, c.Backend, c.Service, c.KeyID, c.Operation, c.Discovery).
		Scan(&out.GatewayID, &out.TargetID, &out.Mode, &out.OwnerID, &out.CredentialID, &out.Ref, &out.DiscoveryEnabled)
	if errors.Is(err, sql.ErrNoRows) {
		return Selection{}, nil
	}
	return out, err
}

const insertCheck = `INSERT INTO events(request_id,action,actor_id,gateway_id,key_id,target_id,operation,credential_id,decision) VALUES `

func (s Store) Record(ctx context.Context, c Call, v Selection, reason string) error {
	action := "check"
	if c.Discovery {
		action = "check_discovery"
	}
	args := []any{c.RequestID, action, v.OwnerID, v.GatewayID, c.KeyID, v.TargetID, c.Operation, v.CredentialID, reason}
	if s.local != nil {
		return s.recordSQLite(ctx, args)
	}
	tag, err := s.DB.Exec(ctx, insertCheck+"($1,$2,$3,$4,$5,$6,$7,$8,$9)", args...)
	if err != nil {
		return err
	}
	return expectOne(tag)
}

var ErrConflict = errors.New("invalid ownership, state or version")

type Change struct {
	Actor, Gateway, Key, Target, Operation, Credential string
}

const auditChange = `INSERT INTO events(action,actor_id,gateway_id,key_id,target_id,operation,credential_id,decision)
    VALUES($1,$2,$3,$4,$5,$6,$7,'committed')`

func (s Store) change(ctx context.Context, a Change, action string, fn func(queries) error) error {
	return s.transaction(ctx, func(tx queries) error {
		if err := fn(tx); err != nil {
			return err
		}
		_, err := tx.exec(ctx, auditChange, action, a.Actor, a.Gateway, a.Key, a.Target, a.Operation, a.Credential)
		return err
	})
}

func expectOne(cmd pgconn.CommandTag) error {
	if cmd.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}

func (s Store) Register(ctx context.Context, a Change, owner string, revoke bool) error {
	action := "register"
	if revoke {
		action = "revoke"
	}
	return s.change(ctx, a, action, func(tx queries) error {
		var permitted bool
		err := tx.row(ctx, `SELECT EXISTS(SELECT 1 FROM users u JOIN registrars r USING(issuer,subject)
   WHERE u.id=$1 AND u.active AND r.gateway_id=$2)`, a.Actor, a.Gateway).Scan(&permitted)
		if err != nil {
			return err
		}
		if !permitted {
			return ErrDenied
		}
		if revoke {
			return tx.one(ctx, "UPDATE gateway_keys SET active=false WHERE gateway_id=$1 AND key_id=$2", a.Gateway, a.Key)
		}
		return registerKey(ctx, tx, a.Gateway, a.Key, owner)
	})
}

func registerKey(ctx context.Context, tx queries, gateway, key, owner string) error {
	return tx.one(ctx, `INSERT INTO gateway_keys(gateway_id,key_id,owner_id)
    SELECT $1,$2,id FROM users WHERE id=$3 AND active
    ON CONFLICT(gateway_id,key_id) DO UPDATE SET active=gateway_keys.active
    WHERE gateway_keys.active AND gateway_keys.owner_id=excluded.owner_id`, gateway, key, owner)
}

func (s Store) Bind(ctx context.Context, a Change, remove bool) error {
	return s.BindOperations(ctx, a, []string{a.Operation}, remove)
}

func (s Store) BindOperations(ctx context.Context, a Change, operations []string, remove bool) error {
	// Overlapping batches must acquire binding locks in the same order.
	operations = slices.Sorted(slices.Values(operations))
	if len(operations) == 0 || operations[0] == "" {
		return ErrConflict
	}
	action := "bind"
	if remove {
		action = "unbind"
	}
	statement := `INSERT INTO bindings(gateway_id,key_id,target_id,operation,owner_id,credential_id)
   SELECT k.gateway_id,k.key_id,t.id,$4,k.owner_id,c.id
   FROM gateway_keys k JOIN targets t USING(gateway_id)
   JOIN credentials c ON c.target_id=t.id AND c.owner_id=k.owner_id
   WHERE k.gateway_id=$1 AND k.key_id=$2 AND t.id=$3 AND k.owner_id=$5 AND c.id=$6
    AND t.mode='Personal' AND k.active AND c.status='active'
   ` + s.postgresOnly("FOR SHARE OF k,c") + `
   ON CONFLICT(gateway_id,key_id,target_id,operation) DO UPDATE SET credential_id=excluded.credential_id
   WHERE bindings.owner_id=excluded.owner_id`
	if remove {
		statement = `DELETE FROM bindings WHERE gateway_id=$1 AND key_id=$2 AND target_id=$3 AND operation=$4 AND owner_id=$5`
	}
	return s.transaction(ctx, func(tx queries) error {
		var batch pgx.Batch
		for _, op := range operations {
			args := []any{a.Gateway, a.Key, a.Target, op, a.Actor}
			if !remove {
				args = append(args, a.Credential)
			}
			audit := []any{action, a.Actor, a.Gateway, a.Key, a.Target, op, a.Credential}
			if tx.local != nil {
				if err := tx.one(ctx, statement, args...); err != nil {
					return err
				}
				if err := tx.one(ctx, auditChange, audit...); err != nil {
					return err
				}
			} else {
				batch.Queue(statement, args...).Exec(expectOne)
				batch.Queue(auditChange, audit...)
			}
		}
		if tx.local != nil {
			return nil
		}
		return tx.pg.SendBatch(ctx, &batch).Close()
	})
}

func (s Store) BindDiscovery(ctx context.Context, a Change, remove bool) error {
	if a.Operation != "" {
		return ErrConflict
	}
	if remove {
		return s.change(ctx, a, "unbind_discovery", func(tx queries) error {
			return tx.one(ctx, `DELETE FROM discovery_bindings WHERE gateway_id=$1 AND key_id=$2 AND target_id=$3 AND owner_id=$4`, a.Gateway, a.Key, a.Target, a.Actor)
		})
	}
	return s.change(ctx, a, "bind_discovery", func(tx queries) error {
		return tx.one(ctx, `INSERT INTO discovery_bindings(gateway_id,key_id,target_id,owner_id,credential_id)
   SELECT k.gateway_id,k.key_id,t.id,k.owner_id,c.id
   FROM gateway_keys k JOIN discovery_targets t USING(gateway_id)
   JOIN credentials c ON c.target_id=t.id AND c.owner_id=k.owner_id
   WHERE k.gateway_id=$1 AND k.key_id=$2 AND t.id=$3 AND k.owner_id=$4 AND c.id=$5
    AND k.active AND c.status='active'
   `+s.postgresOnly("FOR SHARE OF k,c")+`
   ON CONFLICT(gateway_id,key_id,target_id) DO UPDATE SET credential_id=excluded.credential_id
   WHERE discovery_bindings.owner_id=excluded.owner_id`, a.Gateway, a.Key, a.Target, a.Actor, a.Credential)
	})
}

// Put writes to a fresh, immutable reference. The durable cleanup candidate is created
// before the write. Only the transaction publishing the ref can disarm it.
func (s Store) Put(ctx context.Context, a Change, name, value string, version int64) (string, error) {
	if !ValidToken(value) {
		return "", ErrConflict
	}
	creating := a.Credential == ""
	action := "rotate"
	if creating {
		a.Credential = ID()
		action = "create"
	}
	ref := ID()
	// Serialize staging with deletion so an in-flight rotation is visible to cleanup.
	stage := `INSERT INTO secret_objects(ref,credential_id,cleanup_after)
   SELECT $1,$2,now()+interval '1 hour' FROM `
	if s.local != nil {
		stage = `INSERT INTO secret_objects(ref,credential_id,cleanup_after)
   SELECT $1,$2,unixepoch()+3600 FROM `
	}
	var err error
	if creating {
		err = s.queries().one(ctx, stage+"targets WHERE id=$3 AND mode='Personal'", ref, a.Credential, a.Target)
	} else {
		err = s.queries().one(ctx, stage+`credentials WHERE id=$2 AND owner_id=$3 AND version=$4
     AND status='active'`+s.postgresOnly(" FOR UPDATE"), ref, a.Credential, a.Actor, version)
	}
	if err != nil {
		return "", err
	}
	if err = s.Secrets.Write(ctx, ref, value); err != nil {
		return "", err
	}
	err = s.change(ctx, a, action, func(tx queries) error {
		if err := tx.one(ctx, "UPDATE secret_objects SET published=true,cleanup_after=NULL WHERE ref=$1", ref); err != nil {
			return err
		}
		if creating {
			return tx.one(ctx, `INSERT INTO credentials(id,owner_id,target_id,name,ref) VALUES($1,$2,$3,$4,$5)`, a.Credential, a.Actor, a.Target, name, ref)
		}
		var old string
		err := tx.row(ctx, `SELECT ref FROM credentials WHERE id=$1 AND owner_id=$2 AND version=$3 AND status='active'`+s.postgresOnly(" FOR UPDATE"), a.Credential, a.Actor, version).Scan(&old)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if err = tx.one(ctx, "UPDATE credentials SET version=version+1,ref=$1 WHERE id=$2", ref, a.Credential); err != nil {
			return err
		}
		return tx.one(ctx, "UPDATE secret_objects SET cleanup_after="+s.now()+" WHERE ref=$1", old)
	})
	return a.Credential, err
}

func (s Store) Disable(ctx context.Context, a Change, remove bool) error {
	action := "disable"
	if remove {
		action = "delete"
	}
	return s.change(ctx, a, action, func(tx queries) error {
		if !remove {
			return tx.one(ctx, `UPDATE credentials SET status='disabled' WHERE id=$1 AND owner_id=$2 AND status IN ('disabled','active')`, a.Credential, a.Actor)
		}
		if err := tx.one(ctx, `UPDATE credentials SET status='deleting',ref=NULL WHERE id=$1 AND owner_id=$2 AND status IN ('disabled','active')`, a.Credential, a.Actor); err != nil {
			return err
		}
		if _, err := tx.exec(ctx, "DELETE FROM bindings WHERE credential_id=$1", a.Credential); err != nil {
			return err
		}
		if _, err := tx.exec(ctx, "DELETE FROM discovery_bindings WHERE credential_id=$1", a.Credential); err != nil {
			return err
		}
		return tx.one(ctx, "UPDATE secret_objects SET cleanup_after="+s.now()+" WHERE credential_id=$1 AND cleanup_after IS NULL", a.Credential)
	})
}

// CleanOne claims one unreferenced object. A failed or ambiguous external
// operation leaves the queue entry intact for a later, idempotent retry.
func (s Store) CleanOne(ctx context.Context) (bool, error) {
	var ref, id string
	var published bool
	err := s.transaction(ctx, func(tx queries) error {
		err := tx.row(ctx, `SELECT ref,credential_id,published FROM secret_objects o WHERE cleanup_after<=`+s.now()+`
    AND NOT EXISTS (SELECT 1 FROM credentials c WHERE c.ref=o.ref)
    ORDER BY cleanup_after LIMIT 1`+s.postgresOnly(" FOR UPDATE SKIP LOCKED")).Scan(&ref, &id, &published)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// Only a never-published write candidate can legitimately have no version.
		if err = s.Secrets.Destroy(ctx, ref); err != nil && (published || !errors.Is(err, ErrAbsent)) {
			return err
		}
		if err = tx.one(ctx, "DELETE FROM secret_objects WHERE ref=$1", ref); err != nil {
			return err
		}
		// Multiple workers can retire different versions of the same credential.
		if tx.pg != nil {
			if _, err = tx.exec(ctx, "SELECT 1 FROM credentials WHERE id=$1 AND status='deleting' FOR UPDATE", id); err != nil {
				return err
			}
		}
		_, err = tx.exec(ctx, `UPDATE credentials SET status='destroyed' WHERE id=$1 AND status='deleting'
    AND NOT EXISTS (SELECT 1 FROM secret_objects WHERE credential_id=$1)`, id)
		return err
	})
	if err != nil && ref != "" {
		retry := "now()+interval '1 minute'"
		if s.local != nil {
			retry = "unixepoch()+60"
		}
		_, _ = s.queries().exec(ctx, "UPDATE secret_objects SET cleanup_after="+retry+" WHERE ref=$1 AND cleanup_after IS NOT NULL", ref)
	}
	return ref != "", err
}

func (s Store) Cleanup(ctx context.Context, onError func()) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if _, err := s.queries().exec(ctx, "DELETE FROM sessions WHERE expires<="+s.now()); err != nil {
				onError()
			}
			for range 100 {
				more, err := s.CleanOne(ctx)
				if err != nil {
					onError()
					break
				}
				if !more {
					break
				}
			}
		}
	}
}
