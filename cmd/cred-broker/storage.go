package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"cred-broker/internal/broker"
	"cred-broker/internal/filestore"
	"cred-broker/internal/openbao"

	"github.com/jackc/pgx/v5/pgxpool"
)

type secretBackend interface {
	broker.SecretStore
	Ready(context.Context) error
}

type storageConfig struct {
	metadata, secrets, dir string
}

func storageSettings() (storageConfig, error) {
	cfg := storageConfig{os.Getenv("METADATA_BACKEND"), os.Getenv("SECRETS_BACKEND"), os.Getenv("DATA_DIR")}
	if cfg.dir == "" {
		cfg.dir = "/data"
	}
	// Legacy deployments configured the external services via env alone.
	// A partially configured external backend must never fall back to local files.
	_, hasDB := os.LookupEnv("DATABASE_URL")
	hasBao := false
	for _, name := range []string{"BAO_KV_URL", "BAO_TOKEN", "BAO_TOKEN_FILE"} {
		if _, ok := os.LookupEnv(name); ok {
			hasBao = true
		}
	}
	if cfg.metadata == "" {
		cfg.metadata = "sqlite"
		if hasDB {
			cfg.metadata = "postgres"
		}
	}
	if cfg.secrets == "" {
		cfg.secrets = "file"
		if hasBao {
			cfg.secrets = "openbao"
		}
	}
	switch cfg.metadata {
	case "sqlite":
		if hasDB {
			return cfg, errors.New("sqlite conflicts with DATABASE_URL")
		}
	case "postgres":
		if os.Getenv("DATABASE_URL") == "" {
			return cfg, errors.New("postgres requires DATABASE_URL")
		}
	default:
		return cfg, errors.New("METADATA_BACKEND must be sqlite or postgres")
	}
	switch cfg.secrets {
	case "file":
		if hasBao {
			return cfg, errors.New("file storage conflicts with OpenBao settings")
		}
		if os.Getenv("MASTER_KEY_FILE") == "" {
			return cfg, errors.New("file storage requires MASTER_KEY_FILE")
		}
	case "openbao":
		if _, ok := os.LookupEnv("MASTER_KEY_FILE"); ok {
			return cfg, errors.New("openbao conflicts with MASTER_KEY_FILE")
		}
	default:
		return cfg, errors.New("SECRETS_BACKEND must be file or openbao")
	}
	return cfg, nil
}

func postgres(ctx context.Context) (*pgxpool.Pool, error) {
	cfg, err := databaseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		return nil, err
	}
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("invalid database configuration")
	}
	return p, nil
}

func (cfg storageConfig) metadataStore(ctx context.Context) (broker.Store, error) {
	if cfg.metadata == "sqlite" {
		dir := filepath.Join(cfg.dir, "metadata")
		if _, err := os.Lstat(filepath.Join(dir, "broker.db")); errors.Is(err, os.ErrNotExist) {
			for _, d := range []string{dir, filepath.Join(cfg.dir, "secrets")} {
				if _, err := os.Lstat(d); !errors.Is(err, os.ErrNotExist) {
					return broker.Store{}, errors.New("missing SQLite database in existing storage, restore matching metadata")
				}
			}
		}
		return broker.OpenSQLite(ctx, dir)
	}
	p, err := postgres(ctx)
	if err != nil {
		return broker.Store{}, err
	}
	if _, err = p.Exec(ctx, "SELECT c.id FROM credentials c, discovery_targets, discovery_bindings LIMIT 0"); err != nil {
		p.Close()
		return broker.Store{}, errors.New("database or schema unavailable, check discovery migration")
	}
	return broker.Store{DB: p}, nil
}

func (cfg storageConfig) openSecrets(ctx context.Context, db broker.Store) (secretBackend, func(), error) {
	binding, err := db.StorageBinding(ctx)
	if err != nil {
		return nil, nil, err
	}
	if cfg.secrets == "openbao" {
		address := strings.TrimRight(os.Getenv("BAO_KV_URL"), "/")
		kv, err := openbao.NewWithToken(address, os.Getenv("BAO_TOKEN"), os.Getenv("BAO_TOKEN_FILE"))
		if err != nil {
			return nil, nil, err
		}
		// Do not pin a typo or an unavailable mount on first start.
		if binding == "" && kv.Ready(ctx) != nil {
			return nil, nil, errors.New("verify OpenBao mount and token before initializing storage")
		}
		// Pre-existing PostgreSQL schemas have no storage identity table.
		if binding != "openbao" {
			err = db.PinStorage(ctx, fmt.Sprintf("openbao:%x", sha256.Sum256([]byte(address))))
		}
		if err != nil {
			return nil, nil, err
		}
		return kv, func() {}, nil
	}
	if binding != "" && !strings.HasPrefix(binding, "file:") {
		return nil, nil, errors.New("database requires OpenBao, refusing storage backend change")
	}
	path := filepath.Join(cfg.dir, "secrets")
	if binding == "" {
		// Missing metadata beside an existing vault requires deliberate recovery.
		if _, err := os.Lstat(filepath.Join(path, "manifest")); !errors.Is(err, os.ErrNotExist) {
			return nil, nil, errors.New("existing key store is not bound to this database, restore matching metadata")
		}
	}
	kv, err := filestore.Open(path, os.Getenv("MASTER_KEY_FILE"), binding == "")
	if err != nil {
		return nil, nil, err
	}
	if err = db.PinStorage(ctx, "file:"+kv.ID()); err != nil {
		kv.Close()
		return nil, nil, err
	}
	return kv, func() { kv.Close() }, nil
}
