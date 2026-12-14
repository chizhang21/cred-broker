package management

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cred-broker/internal/broker"
)

type writeCounter struct {
	broker.SecretStore
	writes int
	fail   bool
}

func (s *writeCounter) Write(_ context.Context, _, value string) error {
	s.writes++
	if s.fail {
		return errors.New("private diagnostic " + value)
	}
	return nil
}

func isolationServer(t testing.TB) (*server, *writeCounter, string) {
	t.Helper()
	ctx := t.Context()
	db, err := broker.OpenSQLite(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	secrets := new(writeCounter)
	db.Secrets = secrets
	check := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	expiry := time.Now().Add(time.Hour)
	check(db.CreateSession(ctx, "issuer", "alice", hash("owner"), expiry))
	check(db.CreateSession(ctx, "issuer", "bob", hash("other"), expiry))
	check(db.CreateSession(ctx, "foreign", "alice", hash("foreign"), expiry))
	check(db.CreateSession(ctx, "issuer", "alice", hash("expired"), time.Now().Add(-time.Hour)))
	check(db.CreateSession(ctx, "issuer", "alice", hash("revoked"), expiry))
	check(db.Logout(ctx, hash("revoked")))
	alice, err := db.SessionUser(ctx, hash("owner"), "issuer")
	check(err)
	check(db.Provision(ctx, broker.Provision{GatewayID: "gw", RegistrarUserID: alice,
		ClientURI: "spiffe://lab/gw", TargetID: "service", Mode: "Personal", Service: "tool", Backend: "test", DiscoveryEnabled: true}))
	check(db.Register(ctx, broker.Change{Actor: alice, Gateway: "gw", Key: "device"}, alice, false))
	return &server{store: db, issuer: "issuer", catalog: "{}"}, secrets, alice
}

func TestManagementIsolation(t *testing.T) {
	s, secrets, alice := isolationServer(t)
	handler := s.routes()
	request := func(session, method, path, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sessionName, Value: session})
		r.Header.Set("X-Cred-Broker", "1")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		response := w.Body.String()
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" ||
			strings.Contains(response, "private-value") || (want >= 400 && response != "") {
			t.Fatalf("%s %s unexpected status or disclosure: status=%d want=%d", method, path, w.Code, want)
		}
		return response
	}
	request("other", "PUT", "/v1/gateways/gw/keys/device", `{"ownerId":"`+alice+`"}`, 403)
	body := `{"targetId":"service","name":"private-name","value":"private-value"}`
	secrets.fail = true
	request("owner", "POST", "/v1/credentials", body, 503)
	secrets.fail = false
	var created struct{ CredentialID string }
	result := request("owner", "POST", "/v1/credentials", body, 201)
	if json.Unmarshal([]byte(result), &created) != nil || created.CredentialID == "" {
		t.Fatal("missing credential ID")
	}
	id := created.CredentialID
	for _, path := range []string{"/v1/bindings/gw/device/service/echo", "/v1/discovery-bindings/gw/device/service"} {
		input := `{"credentialId":"` + id + `"}`
		request("owner", "PUT", path, input, 204)
		request("other", "PUT", path, input, 409)
		request("other", "DELETE", path, "", 409)
	}
	request("other", "POST", "/v1/credentials/"+id+"/disable", "", 409)
	request("other", "DELETE", "/v1/credentials/"+id, "", 409)
	owner := request("owner", "GET", "/v1/me", "", 200)
	other := request("other", "GET", "/v1/me", "", 200)
	if !strings.Contains(owner, id) || strings.Contains(other, id) || strings.Contains(other, "private-name") {
		t.Fatal("profiles not isolated")
	}
	for _, crossSite := range []bool{false, true} {
		r := httptest.NewRequest("POST", "/logout", nil)
		r.AddCookie(&http.Cookie{Name: sessionName, Value: "owner"})
		if crossSite {
			r.Header.Set("X-Cred-Broker", "1")
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatal("logout accepted without the write header or from a different site")
		}
	}
	request("owner", "POST", "/logout", "", 204)
	request("owner", "GET", "/v1/me", "", 401)
	request("other", "GET", "/v1/me", "", 200)
}

// Use a real owner's credential ID and a valid version. The session must still
// block replacement before any secret is staged outside the metadata store.
func FuzzCrossUserRotation(f *testing.F) {
	s, secrets, alice := isolationServer(f)
	id, err := s.store.Put(f.Context(), broker.Change{Actor: alice, Target: "service"}, "private", "original", 0)
	if err != nil {
		f.Fatal(err)
	}
	handler := s.routes()
	sessions := []string{"other", "foreign", "expired", "revoked"}
	for i := range sessions {
		f.Add(uint8(i), []byte(`{"version":1,"value":"replacement"}`), false)
	}
	f.Add(uint8(0), []byte(`{"version":1,"value":"replacement"}`), true)
	f.Add(uint8(0), []byte(`{"ownerId":"alice","version":1,"value":"replacement"}`), false)
	f.Fuzz(func(t *testing.T, index uint8, body []byte, staleTab bool) {
		session := sessions[int(index)%len(sessions)]
		r := httptest.NewRequest(http.MethodPost, "/v1/credentials/"+id+"/rotate", bytes.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sessionName, Value: session})
		r.Header.Set("X-Cred-Broker", "1")
		if staleTab {
			r.Header.Set("X-Cred-Broker-User", alice)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		rejected := w.Code == http.StatusUnauthorized
		if session == "other" {
			rejected = w.Code == http.StatusConflict || (!staleTab && w.Code == http.StatusBadRequest)
		}
		if !rejected || secrets.writes != 1 || w.Body.Len() != 0 {
			t.Fatalf("rotation isolation failed: status=%d writes=%d response bytes=%d", w.Code, secrets.writes, w.Body.Len())
		}
	})
}
