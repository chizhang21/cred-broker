package broker

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

//go:embed sqlite.sql
var sqliteSchema string

// SQLite uses its rollback journal and one connection. Begin immediate makes
// the writer exclusion apply even when the first statement is a read.
func OpenSQLite(ctx context.Context, dir string) (Store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Store{}, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return Store{}, err
	}
	path := filepath.Join(dir, "broker.db")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	fresh := err == nil
	if fresh {
		if err = f.Close(); err != nil {
			return Store{}, err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return Store{}, err
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return Store{}, errors.New("expected a regular SQLite metadata file")
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)&_txlock=immediate"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return Store{}, err
	}
	db.SetMaxOpenConns(1)
	s := Store{local: db, localPath: path, audit: &sqliteAudit{}}
	if fresh {
		err = s.transaction(ctx, func(tx queries) error {
			_, err := tx.exec(ctx, sqliteSchema+"\nPRAGMA user_version=1;")
			return err
		})
		if err != nil {
			db.Close()
			return Store{}, err
		}
	}
	var version int
	if err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		db.Close()
		return Store{}, errors.New("invalid or unsupported SQLite metadata schema")
	}
	// A restored database may have the expected version but an incomplete schema.
	if _, err = db.ExecContext(ctx, `SELECT users.id,sessions.digest,gateways.client_uri,registrars.subject,
 targets.discovery_enabled,gateway_keys.key_id,secret_objects.published,credentials.ref,
 bindings.operation,events.action,discovery_targets.id,discovery_bindings.credential_id,broker_storage.binding
 FROM users,sessions,gateways,registrars,targets,gateway_keys,secret_objects,credentials,
 bindings,events,discovery_targets,discovery_bindings,broker_storage LIMIT 0`); err != nil {
		db.Close()
		return Store{}, errors.New("incomplete SQLite metadata schema")
	}
	return s, nil
}

// Never switch a populated database between providers, or associate it with
// another encrypted directory. Older PostgreSQL schemas used OpenBao only.
func (s Store) StorageBinding(ctx context.Context) (string, error) {
	if s.local == nil {
		var legacy bool
		err := s.DB.QueryRow(ctx, "SELECT to_regclass('broker_storage') IS NULL").Scan(&legacy)
		if err != nil {
			return "", err
		}
		if legacy {
			return "openbao", nil
		}
	}
	var binding string
	err := s.queries().row(ctx, "SELECT binding FROM broker_storage WHERE singleton=1").Scan(&binding)
	if errors.Is(err, sql.ErrNoRows) {
		var used bool
		if err = s.queries().row(ctx, "SELECT EXISTS(SELECT 1 FROM secret_objects) OR EXISTS(SELECT 1 FROM credentials)").Scan(&used); err != nil {
			return "", err
		}
		if used {
			return "", errors.New("storage identity missing on existing database")
		}
		return "", nil
	}
	if err == nil && binding == "" {
		return "", errors.New("invalid storage identity")
	}
	return binding, err
}

func (s Store) PinStorage(ctx context.Context, binding string) error {
	current, err := s.StorageBinding(ctx)
	if err != nil {
		return err
	}
	if current == "" {
		// No UPDATE privilege is granted. Concurrent initial starts must agree.
		if _, err = s.queries().exec(ctx, `INSERT INTO broker_storage(singleton,binding) VALUES(1,$1)
     ON CONFLICT(singleton) DO NOTHING`, binding); err != nil {
			return err
		}
		if current, err = s.StorageBinding(ctx); err != nil {
			return err
		}
	}
	if current != binding {
		return errors.New("secret storage does not match metadata, restore the original backend and data")
	}
	return nil
}

// Provision is the SQLite equivalent of the platform owner's registry SQL.
type Provision struct {
	GatewayID        string `json:"gatewayId"`
	ClientURI        string `json:"clientURI"`
	RegistrarUserID  string `json:"registrarUserId,omitempty"`
	KeyID            string `json:"keyId,omitempty"`
	TargetID         string `json:"targetId"`
	Backend          string `json:"backend"`
	Service          string `json:"service"`
	Mode             string `json:"mode"`
	DiscoveryEnabled bool   `json:"discoveryEnabled"`
}

// Repeating the same registration is safe, changing existing routing is not.
func (s Store) Provision(ctx context.Context, p Provision) error {
	if s.local == nil || p.ClientURI == LocalIssuer || (p.KeyID == "") == (p.RegistrarUserID == "") {
		return ErrDenied
	}
	return s.transaction(ctx, func(tx queries) error {
		var mode int
		if err := tx.row(ctx, "PRAGMA application_id").Scan(&mode); err != nil {
			return err
		}
		if (mode == localMode) != (p.KeyID != "") {
			return ErrDenied
		}
		if err := tx.one(ctx, `INSERT INTO gateways(id,client_uri) VALUES($1,$2)
    ON CONFLICT(id) DO UPDATE SET client_uri=excluded.client_uri WHERE gateways.client_uri=excluded.client_uri`, p.GatewayID, p.ClientURI); err != nil {
			return err
		}
		if err := tx.one(ctx, `INSERT INTO targets(id,gateway_id,backend,service,mode,discovery_enabled) VALUES($1,$2,$3,$4,$5,$6)
    ON CONFLICT(id) DO UPDATE SET service=excluded.service WHERE targets.gateway_id=excluded.gateway_id
      AND targets.backend=excluded.backend AND targets.service=excluded.service AND targets.mode=excluded.mode
      AND targets.discovery_enabled=excluded.discovery_enabled`, p.TargetID, p.GatewayID, p.Backend, p.Service, p.Mode, p.DiscoveryEnabled); err != nil {
			return err
		}
		if mode == localMode {
			// Only the operator can attach a verified key ID. A local login
			// must never grant the right to claim other keys on the gateway.
			var owner string
			if err := tx.row(ctx, "SELECT id FROM users WHERE issuer=$1 AND subject=$2 AND active", LocalIssuer, LocalSubject).Scan(&owner); err != nil {
				return err
			}
			if err := registerKey(ctx, tx, p.GatewayID, p.KeyID, owner); err != nil {
				return err
			}
		} else if err := tx.one(ctx, `INSERT INTO registrars(gateway_id,issuer,subject)
    SELECT $1,issuer,subject FROM users WHERE id=$2 AND active
    ON CONFLICT(gateway_id,issuer,subject) DO UPDATE SET subject=excluded.subject`, p.GatewayID, p.RegistrarUserID); err != nil {
			return err
		}
		return tx.one(ctx, `INSERT INTO events(action,gateway_id,target_id,key_id,decision) VALUES('provision',$1,$2,nullif($3,''),'committed')`, p.GatewayID, p.TargetID, p.KeyID)
	})
}
