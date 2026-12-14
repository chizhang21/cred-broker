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

// provision is a local operator action, never exposed on the management API.
// Only a verified OIDC user already present in integrated mode can register keys.
func provision(ctx context.Context, input io.Reader) error {
	cfg, err := storageSettings()
	if err != nil {
		return err
	}
	if cfg.metadata != "sqlite" {
		return errors.New("provision is for SQLite; use the database owner for PostgreSQL")
	}
	if _, err := os.Stat(filepath.Join(cfg.dir, "metadata", "broker.db")); err != nil {
		return errors.New("start the SQLite service before provisioning")
	}
	var spec broker.Provision
	r := &io.LimitedReader{R: input, N: 8193}
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if d.Decode(&spec) != nil || d.Decode(new(any)) != io.EOF || r.N == 0 {
		return errors.New("expected a single provision JSON object")
	}
	for _, v := range []string{spec.GatewayID, spec.TargetID, spec.Backend, spec.Service, spec.RegistrarUserID} {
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
	db, err := cfg.metadataStore(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.CheckIntegrated(ctx); err != nil {
		return err
	}
	if err = db.Provision(ctx, spec); err != nil {
		return errors.New("provision failed: check active registrar user, gateway identity and target conflicts")
	}
	return nil
}
