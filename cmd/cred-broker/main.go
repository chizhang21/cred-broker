package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"cred-broker/deploy"
	"cred-broker/internal/agentgateway"
	"cred-broker/internal/broker"
	"cred-broker/internal/management"
	"cred-broker/internal/transport"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

// Validate all pgx dial candidates, including the plaintext fallback of
// sslmode=prefer. Local development may use loopback or a Unix socket.
func databaseConfig(dsn string) (*pgxpool.Config, error) {
	if dsn == "" {
		return nil, errors.New("DATABASE_URL required")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid database configuration")
	}
	valid := func(host string, c *tls.Config) bool {
		return filepath.IsAbs(host) || net.ParseIP(host).IsLoopback() ||
			c != nil && !c.InsecureSkipVerify && c.ServerName != ""
	}
	conn := cfg.ConnConfig
	if !valid(conn.Host, conn.TLSConfig) {
		return nil, errors.New("remote PostgreSQL requires sslmode=verify-full")
	}
	for _, f := range conn.Fallbacks {
		if !valid(f.Host, f.TLSConfig) {
			return nil, errors.New("remote PostgreSQL fallback requires sslmode=verify-full")
		}
	}
	return cfg, nil
}

func managementHandler(api http.Handler, db broker.Store, store secretBackend) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", api)
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if db.Ping(ctx) != nil || store.Ready(ctx) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// Accept the previous Helm names on upgrade. Direct deployments without
// CRED_BROKER_MODE continue to require OIDC.
func localMode() bool {
	mode := os.Getenv("CRED_BROKER_MODE")
	return mode == "local" || mode == "standalone"
}

func run(ctx context.Context) error {
	local := localMode()
	if mode := os.Getenv("CRED_BROKER_MODE"); !local && mode != "" && mode != "oidc" && mode != "integrated" {
		return errors.New("CRED_BROKER_MODE must be local or oidc")
	}
	if len(os.Args) > 1 {
		if len(os.Args) == 2 {
			switch os.Args[1] {
			case "local-password", "local-cert":
				return printLocal(os.Args[1])
			case "init-master":
				return initMaster(ctx)
			case "provision":
				return provision(ctx, os.Stdin)
			}
		}
		if local {
			if len(os.Args) == 4 && os.Args[1] == "revoke" {
				db, err := operatorDB(ctx)
				if err != nil {
					return err
				}
				defer db.Close()
				return db.RevokeLocal(ctx, os.Args[2], os.Args[3])
			}
			return errors.New("usage: cred-broker [provision|revoke <gatewayId> <keyId>|local-password|local-cert]")
		}
		if len(os.Args) != 2 || (os.Args[1] != "init-db" && os.Args[1] != "migrate-discovery" && os.Args[1] != "bootstrap-db") {
			return errors.New("usage: cred-broker [provision|init-db|migrate-discovery|bootstrap-db]")
		}
		if backend := os.Getenv("METADATA_BACKEND"); backend != "" && backend != "postgres" {
			return errors.New("database commands are for PostgreSQL, SQLite initializes on first start")
		}
		pool, err := postgres(ctx)
		if err != nil {
			return err
		}
		defer pool.Close()
		sql := broker.DiscoverySchema
		if os.Args[1] != "migrate-discovery" {
			sql = broker.BaseSchema + "\n" + sql
		}
		if os.Args[1] == "bootstrap-db" {
			// One simple-query transaction. Conflicting tables, a missing runtime
			// role or failed grants must leave the database untouched.
			sql += `
DO $$ BEGIN
  IF current_user = 'cred_broker_runtime' THEN
    RAISE EXCEPTION 'separate schema owner required';
  END IF;
END $$;
` + deploy.RuntimeGrants
		}
		if _, err := pool.Exec(ctx, sql); err != nil {
			return fmt.Errorf("%s failed, verify current schema and database permissions", os.Args[1])
		}
		return nil
	}
	cfg, err := storageSettings()
	if err != nil {
		return err
	}
	if local {
		if err := prepareLocal(cfg, localDir); err != nil {
			return err
		}
	}
	db, err := cfg.metadataStore(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if local {
		err = db.SetupLocal(ctx)
	} else {
		err = db.CheckIntegrated(ctx)
	}
	if err != nil {
		return err
	}
	store, closeStore, err := cfg.openSecrets(ctx, db)
	if err != nil {
		return err
	}
	defer closeStore()
	db.Secrets = store
	var handler http.Handler
	cert, key, ca := os.Getenv("TLS_CERT"), os.Getenv("TLS_KEY"), os.Getenv("GATEWAY_CA")
	var managementTLS *tls.Config
	if local {
		var password string
		password, managementTLS, err = localLogin(localDir)
		if err == nil {
			handler, err = management.NewLocal(db, os.Getenv("TOOL_CATALOG_FILE"), password)
		}
	} else {
		handler, err = oidcManagement(ctx, db)
		if err == nil {
			managementTLS, err = transport.ServerTLS(cert, key, "")
		}
	}
	if err != nil {
		return err
	}
	gatewayTLS, err := transport.GatewayTLS(cert, key, ca, local)
	if err != nil {
		return fmt.Errorf("gateway TLS: %w", err)
	}
	srv := &http.Server{Addr: ":8443", TLSConfig: managementTLS, Handler: managementHandler(handler, db, store), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second}
	failures := make(chan error, 2)
	listener, err := net.Listen("tcp", ":9443")
	if err != nil {
		return err
	}
	defer listener.Close()
	runtime := grpc.NewServer(grpc.Creds(credentials.NewTLS(gatewayTLS)))
	agentgateway.Register(runtime, broker.Broker{Registry: db, Secrets: store})
	go func() { failures <- runtime.Serve(listener) }()
	log.Print("gateway mTLS :9443")
	go func() { failures <- srv.ListenAndServeTLS("", "") }()
	work, stop := context.WithCancel(ctx)
	defer stop()
	go db.Cleanup(work, func() { log.Print("credential cleanup pending") })
	log.Print("management HTTPS :8443")
	select {
	case <-ctx.Done():
	case err = <-failures:
	}
	stop()
	shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	go func() { <-shutdown.Done(); runtime.Stop() }()
	_ = srv.Shutdown(shutdown)
	runtime.GracefulStop()
	return err
}

func oidcManagement(ctx context.Context, db broker.Store) (http.Handler, error) {
	discovery, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	handler, err := management.New(discovery, db, management.Config{
		ToolCatalogFile: os.Getenv("TOOL_CATALOG_FILE"),
		Issuer:          os.Getenv("OIDC_ISSUER"), ClientID: os.Getenv("OIDC_CLIENT_ID"),
		ClientSecret: os.Getenv("OIDC_CLIENT_SECRET"), RedirectURL: os.Getenv("OIDC_REDIRECT_URL"),
	})
	if err != nil {
		return nil, errors.New("OIDC configuration or discovery failed")
	}
	return handler, nil
}
