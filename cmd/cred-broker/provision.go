package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"cred-broker/internal/broker"
)

func operatorDB(ctx context.Context) (broker.Store, error) {
	cfg, err := storageSettings()
	if err != nil {
		return broker.Store{}, err
	}
	if cfg.metadata != "sqlite" {
		return broker.Store{}, errors.New("this command requires SQLite, use the database owner for PostgreSQL")
	}
	if _, err := os.Stat(filepath.Join(cfg.dir, "metadata", "broker.db")); err != nil {
		return broker.Store{}, errors.New("start the SQLite service before provisioning")
	}
	return cfg.metadataStore(ctx)
}

// The operator registers one verified key ID for the local owner, or grants
// an existing OIDC user permission to manage key ownership for this gateway.
func provision(ctx context.Context, input io.Reader) error {
	var spec broker.Provision
	r := &io.LimitedReader{R: input, N: 8193}
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if d.Decode(&spec) != nil || d.Decode(new(any)) != io.EOF || r.N == 0 {
		return errors.New("expected a single provision JSON object")
	}
	identity := spec.RegistrarUserID
	if localMode() {
		if spec.RegistrarUserID != "" {
			return errors.New("local login requires keyId, not registrarUserId")
		}
		identity = spec.KeyID
	} else if spec.KeyID != "" {
		return errors.New("OIDC requires registrarUserId, not keyId")
	}
	for _, v := range []string{spec.GatewayID, spec.TargetID, spec.Backend, spec.Service, identity} {
		if strings.TrimSpace(v) == "" || !broker.ValidField(v) {
			return errors.New("invalid or empty provision identifier")
		}
	}
	u, err := url.Parse(spec.ClientURI)
	if err != nil || !u.IsAbs() || u.User != nil || len(spec.ClientURI) > 1024 {
		return errors.New("invalid gateway client URI SAN")
	}
	if spec.Mode != "Personal" && (spec.Mode != "None" || spec.DiscoveryEnabled) {
		return errors.New("use mode Personal or None, discovery requires Personal")
	}
	db, err := operatorDB(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if !localMode() {
		if err := db.CheckIntegrated(ctx); err != nil {
			return err
		}
	}
	if err = db.Provision(ctx, spec); err != nil {
		return errors.New("provision failed: check active user, gateway identity, key and target conflicts")
	}
	return nil
}
