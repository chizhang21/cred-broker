package broker

import (
	"context"
	"errors"
	"strconv"
)

const (
	LocalIssuer  = "urn:cred-broker:local"
	LocalSubject = "owner"

	// SQLite persists application_id in the database header independently
	// of user_version. Older databases have no identity mode marker (zero).
	localMode      = 0x43424c31 // CBL1
	integratedMode = 0x43424931 // CBI1
)

// SetupLocal seeds a single owner once. A new local password on every start
// invalidates previous sessions, but must never reactivate a user or a key.
func (s Store) SetupLocal(ctx context.Context) error {
	if s.local == nil {
		return errors.New("local mode requires SQLite")
	}
	return s.identityMode(ctx, localMode)
}

// CheckIntegrated keeps OIDC deployments separate even before the first login.
func (s Store) CheckIntegrated(ctx context.Context) error {
	if s.local == nil {
		return nil
	}
	return s.identityMode(ctx, integratedMode)
}

func (s Store) identityMode(ctx context.Context, mode int) error {
	return s.transaction(ctx, func(tx queries) error {
		var current int
		if err := tx.row(ctx, "PRAGMA application_id").Scan(&current); err != nil {
			return err
		}
		if current != 0 && current != mode {
			return errors.New("SQLite identity mode mismatch, use a separate database")
		}
		if current == 0 {
			if mode == localMode {
				if err := seedLocal(ctx, tx); err != nil {
					return err
				}
			} else {
				// A logical restore may have lost the header marker.
				var local bool
				if err := tx.row(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE issuer=$1)", LocalIssuer).Scan(&local); err != nil {
					return err
				}
				if local {
					return errors.New("cannot use a local owner database with OIDC")
				}
			}
			if _, err := tx.exec(ctx, "PRAGMA application_id="+strconv.Itoa(mode)); err != nil {
				return err
			}
		}
		if mode == localMode {
			// CreateSession creates unknown users. Never let it replace a lost owner.
			var owner bool
			if err := tx.row(ctx, `SELECT count(*)=1 AND max(issuer=$1 AND subject=$2) FROM users`,
				LocalIssuer, LocalSubject).Scan(&owner); err != nil {
				return err
			}
			if !owner {
				return errors.New("invalid local owner database")
			}
			_, err := tx.exec(ctx, "DELETE FROM sessions")
			return err
		}
		return nil
	})
}

func seedLocal(ctx context.Context, tx queries) error {
	var used bool
	if err := tx.row(ctx, `SELECT EXISTS(
 SELECT 1 FROM users UNION ALL SELECT 1 FROM sessions UNION ALL SELECT 1 FROM gateways
 UNION ALL SELECT 1 FROM registrars UNION ALL SELECT 1 FROM targets UNION ALL SELECT 1 FROM gateway_keys
 UNION ALL SELECT 1 FROM credentials UNION ALL SELECT 1 FROM secret_objects UNION ALL SELECT 1 FROM bindings
 UNION ALL SELECT 1 FROM discovery_bindings UNION ALL SELECT 1 FROM events UNION ALL SELECT 1 FROM broker_storage
)`).Scan(&used); err != nil {
		return err
	}
	if used {
		return errors.New("local mode requires an empty SQLite database")
	}
	_, err := tx.exec(ctx, `
INSERT INTO users(id,issuer,subject) VALUES ($1,$2,$3);
INSERT INTO gateways(id,client_uri) VALUES ('local',$2);
INSERT INTO gateway_keys(gateway_id,key_id,owner_id) VALUES ('local','local',$1);
INSERT INTO targets(id,gateway_id,backend,service,mode,discovery_enabled)
 VALUES ('search','local','local','search','Personal',false);
INSERT INTO events(action,actor_id,gateway_id,key_id,target_id,decision)
 VALUES ('setup_local',$1,'local','local','search','committed');`, ID(), LocalIssuer, LocalSubject)
	return err
}
