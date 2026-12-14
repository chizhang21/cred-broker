package management

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"cred-broker/internal/broker"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSessionStoreUnavailable(t *testing.T) {
	db, err := pgxpool.New(t.Context(), "postgres://127.0.0.1/lab?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	s := server{store: broker.Store{DB: db}}
	req := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	req.AddCookie(&http.Cookie{Name: sessionName, Value: "lab-session"})
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("session store unavailable: status %d", w.Code)
	}
}

func TestDiscoveredEndpoints(t *testing.T) {
	for _, bad := range []string{"", "authorization_endpoint", "token_endpoint", "jwks_uri", "redirect"} {
		t.Run(bad, func(t *testing.T) {
			var base string
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/.well-known/openid-configuration" {
					t.Error("unexpected redirect followed")
					return
				}
				if bad == "redirect" {
					http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
					return
				}
				m := map[string]string{"issuer": base, "authorization_endpoint": base + "/auth", "token_endpoint": base + "/token", "jwks_uri": base + "/keys"}
				if bad != "" {
					m[bad] = "http://issuer.example/insecure"
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(m)
			}))
			defer srv.Close()
			base = srv.URL
			prev := oidcClient
			client := *oidcClient
			client.Transport = srv.Client().Transport
			oidcClient = &client
			defer func() { oidcClient = prev }()
			_, err := New(t.Context(), broker.Store{}, Config{Issuer: base, ClientID: "lab", ClientSecret: "test", RedirectURL: base + "/callback"})
			if (err == nil) != (bad == "") {
				t.Fatalf("unexpected discovery result: %v", err)
			}
		})
	}
}
