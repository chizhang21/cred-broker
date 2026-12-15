package management

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"cred-broker/internal/broker"
	"golang.org/x/oauth2"
)

func TestLocalLogin(t *testing.T) {
	ctx := t.Context()
	db, err := broker.OpenSQLite(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.SetupLocal(ctx); err != nil {
		t.Fatal(err)
	}
	password := oauth2.GenerateVerifier()
	for _, invalid := range []string{"", "short", password + "=", password + "\n", strings.Repeat("!", len(password))} {
		if _, err := NewLocal(db, "", invalid); err == nil {
			t.Fatal("accepted malformed local password")
		}
	}
	path := t.TempDir() + "/catalog.json"
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := NewLocal(db, path, password)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"password":"` + password + `"}`
	for _, tc := range []struct {
		payload, writeHeader, origin string
		status                       int
	}{
		{body, "", "", 403},
		{body, "1", "https://foreign.invalid", 403},
		{`{"password":"wrong"}`, "1", "", 401},
		{`{"password":"wrong","subject":"owner"}`, "1", "", 400},
		{body + "{}", "1", "", 400},
	} {
		r := httptest.NewRequest("POST", "/login", strings.NewReader(tc.payload))
		r.Header.Set("X-Cred-Broker", tc.writeHeader)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status || len(w.Result().Cookies()) > 0 || strings.Contains(w.Body.String(), password) {
			t.Fatalf("login denial: status=%d want=%d", w.Code, tc.status)
		}
	}
	var session *http.Cookie
	request := func(method, path, payload string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(payload))
		r.Header.Set("X-Cred-Broker", "1")
		if session != nil {
			r.AddCookie(session)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), password) {
			t.Fatalf("%s %s: status=%d want=%d", method, path, w.Code, want)
		}
		return w
	}
	request("GET", "/login?ui=1", "", 405)
	request("GET", "/callback", "", 404)
	request("GET", "/v1/me", "", 401)
	index := request("GET", "/", "", 200).Body.String()
	if !strings.Contains(index, `id="local-login"`) || strings.Contains(index, "/login?ui=1") {
		t.Fatal("wrong login UI")
	}
	cookies := request("POST", "/login", body, 204).Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("expected one session cookie")
	}
	session = cookies[0]
	if session.Name != sessionName || session.Value == password || !session.Secure || !session.HttpOnly ||
		session.SameSite != http.SameSiteLaxMode || session.Path != "/" || session.Domain != "" || session.MaxAge != 3600 {
		t.Fatal("insecure local session")
	}
	var me struct {
		UserID  string
		Keys    []struct{ GatewayID, KeyID string }
		Targets []struct {
			TargetID   string
			Operations []string
		}
	}
	profile := request("GET", "/v1/me", "", 200)
	if json.Unmarshal(profile.Body.Bytes(), &me) != nil || me.UserID == "" || len(me.Targets) != 0 || len(me.Keys) != 0 {
		t.Fatal("expected a local owner without gateway access")
	}
	if err := db.Provision(ctx, broker.Provision{GatewayID: "demo", KeyID: "k_123", ClientURI: "spiffe://test/demo",
		TargetID: "search", Backend: "tools", Service: "search-server", Mode: "Personal"}); err != nil {
		t.Fatal(err)
	}
	profile = request("GET", "/v1/me", "", 200)
	if json.Unmarshal(profile.Body.Bytes(), &me) != nil || len(me.Keys) != 1 || me.Keys[0].KeyID != "k_123" ||
		len(me.Targets) != 1 || me.Targets[0].TargetID != "search" || len(me.Targets[0].Operations) != 0 {
		t.Fatal("expected only the provisioned key and target without sample tools")
	}
	// A local cookie must not authenticate the user in an OIDC handler.
	h = (&server{store: db, issuer: "https://issuer.invalid"}).routes()
	request("GET", "/v1/me", "", 401)
	request("POST", "/login", body, 405)
	if index := request("GET", "/", "", 200).Body.String(); strings.Contains(index, "local-login") || !strings.Contains(index, "/login?ui=1") {
		t.Fatal("local login visible in OIDC mode")
	}
	h, err = NewLocal(db, "", password)
	if err != nil {
		t.Fatal(err)
	}
	request("POST", "/logout", "", 204)
	request("GET", "/v1/me", "", 401)
}
