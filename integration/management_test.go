package integration

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"cred-broker/internal/broker"
	"cred-broker/internal/transport"

	"github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
)

// The issuer signs tokens and checks the actual S256 verifier received at the
// token endpoint. The test driver acts as the browser at the authorization step.
func issuer(t *testing.T) (string, func(url.Values, string)) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var nonce, challenge, subject, base string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"issuer": base, "authorization_endpoint": base + "/auth", "token_endpoint": base + "/token", "jwks_uri": base + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if challenge == "" || oauth2.S256ChallengeFromVerifier(r.FormValue("code_verifier")) != challenge {
			w.WriteHeader(401)
			return
		}
		challenge = ""
		claims, _ := json.Marshal(map[string]any{"iss": base, "sub": subject, "aud": "client", "exp": time.Now().Unix() + 300, "iat": time.Now().Unix(), "nonce": nonce})
		signed, err := signer.Sign(claims)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		raw, err := signed.CompactSerialize()
		if err != nil {
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "lab", "token_type": "Bearer", "id_token": raw})
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS, err = transport.ServerTLS("/lab/server.crt", "/lab/server.key", "")
	if err != nil {
		t.Fatal(err)
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	base = srv.URL
	return base, func(q url.Values, sub string) {
		mu.Lock()
		defer mu.Unlock()
		subject, nonce, challenge = sub, q.Get("nonce"), q.Get("code_challenge")
		if nonce == "" || q.Get("code_challenge_method") != "S256" {
			t.Fatal("missing OIDC protection")
		}
	}
}

// Bootstrap is privileged. The long-running Broker must work without
// ownership, write access to platform registrations or access to old events.
func runtimeDatabase(t *testing.T, s broker.Store) string {
	t.Helper()
	ctx := t.Context()
	acl, err := os.ReadFile("/lab/postgres-runtime.sql")
	if err != nil {
		t.Fatal(err)
	}
	schema := s.DB.Config().ConnConfig.RuntimeParams["search_path"]
	role := "runtime_" + schema
	name := pgx.Identifier{role}.Sanitize()
	grants := strings.ReplaceAll(string(acl), "cred_broker_runtime", name)
	if _, err := s.DB.Exec(ctx, "CREATE ROLE "+name+" LOGIN; GRANT USAGE ON SCHEMA "+pgx.Identifier{schema}.Sanitize()+" TO "+name+";\n"+grants); err != nil {
		t.Fatal(err)
	}
	var unexpected bool
	if err := s.DB.QueryRow(ctx, `SELECT has_table_privilege($1,'events','SELECT,UPDATE,DELETE,TRUNCATE')
		OR has_table_privilege($1,'targets','INSERT,UPDATE,DELETE')
		OR has_table_privilege($1,'gateways','INSERT,UPDATE,DELETE')
		OR has_table_privilege($1,'registrars','INSERT,UPDATE,DELETE')
		OR has_column_privilege($1,'gateway_keys','owner_id','UPDATE')
		OR has_column_privilege($1,'users','subject','UPDATE')
		OR has_column_privilege($1,'users','issuer','UPDATE')
		OR has_column_privilege($1,'users','active','UPDATE')`, role).Scan(&unexpected); err != nil || unexpected {
		t.Fatalf("excessive database privilege or check failure: %v", err)
	}
	u, err := url.Parse(pgURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.User(role)
	return u.String() + "&search_path=" + schema
}

func TestManagement(t *testing.T) {
	if os.Getenv("BROKER_BIN") == "" {
		t.Skip("run make integration")
	}
	if os.Getenv("STORAGE_MATRIX") != "1" {
		testManagement(t, false, false)
		return
	}
	for _, test := range []struct {
		name         string
		sqlite, file bool
	}{{"sqlite-file", true, true}, {"sqlite-openbao", true, false}, {"postgres-file", false, true}, {"postgres-openbao", false, false}} {
		t.Run(test.name, func(t *testing.T) { testManagement(t, test.sqlite, test.file) })
	}
}

func testManagement(t *testing.T, sqlite, file bool) {
	ctx := t.Context()
	iss, authorize := issuer(t)
	options := []string{"DATA_DIR=" + t.TempDir()}
	var s broker.Store
	if !sqlite {
		s = labStore(t)
		if _, err := s.DB.Exec(ctx, "INSERT INTO registrars VALUES ('lab',$1,'alice')", iss); err != nil {
			t.Fatal(err)
		}
		options = append(options, "DATABASE_URL="+runtimeDatabase(t, s))
	}
	const base = "https://127.0.0.1:8443"
	tokenFile := t.TempDir() + "/token"
	var tokens []string
	replaceSecret := func(token string) {
		t.Helper()
		tokens = append(tokens, token)
		if err := os.WriteFile(tokenFile+".new", []byte(token), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tokenFile+".new", tokenFile); err != nil {
			t.Fatal(err)
		}
	}
	var master string
	if file {
		raw := make([]byte, 32)
		rand.Read(raw)
		master = string(raw)
		replaceSecret(master)
		options = append(options, "MASTER_KEY_FILE="+tokenFile)
	} else {
		replaceSecret(limitedToken(t))
		options = append(options, "BAO_KV_URL="+baoURL+"secret", "BAO_TOKEN_FILE="+tokenFile)
	}
	cmd := exec.Command(os.Getenv("BROKER_BIN"))
	cmd.Env = append(os.Environ(), options...)
	cmd.Env = append(cmd.Env, "SSL_CERT_FILE=/lab/ca.crt",
		"OIDC_ISSUER="+iss, "OIDC_CLIENT_ID=client", "OIDC_CLIENT_SECRET=secret", "OIDC_REDIRECT_URL="+base+"/callback",
		"TLS_CERT=/lab/server.crt", "TLS_KEY=/lab/server.key", "GATEWAY_CA=/lab/ca.crt")
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Signal(os.Interrupt)
		cmd.Wait()
		for _, secret := range append(tokens, "private-token", "test-gw-") {
			if strings.Contains(output.String(), secret) {
				t.Error("credential logged")
				return
			}
		}
		if t.Failed() {
			t.Log(output.String())
		}
	}()
	for i := 0; i < 60; i++ {
		res, err := http.Get(base + "/v1/me")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 401 {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	request := func(c *http.Client, method, path, body string, want int) string {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Cred-Broker", "1")
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s got %d want %d", method, strings.Split(path, "?")[0], resp.StatusCode, want)
		}
		for _, secret := range append(tokens, "private-token") {
			if bytes.Contains(data, []byte(secret)) {
				t.Fatal("credential in management response")
			}
		}
		return string(data)
	}
	request(http.DefaultClient, "GET", "/livez", "", 204)
	request(http.DefaultClient, "GET", "/readyz", "", 204)
	login := func(sub string, badNonce bool) *http.Client {
		t.Helper()
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := c.Get(base + "/login")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		loc, err := res.Location()
		if err != nil {
			t.Fatal(err)
		}
		q := loc.Query()
		want := 303
		if badNonce {
			q.Set("nonce", "different")
			want = 401
		}
		authorize(q, sub)
		request(c, "GET", "/callback?code=test&state="+q.Get("state"), "", want)
		return c
	}
	// Drive the real gateway against the running broker process, using only
	// the management API for identity, registration, binding and rotation.
	lab := &lab{calls: map[string][]string{}}
	listener, err := net.Listen("tcp", ":18081")
	if err != nil {
		t.Fatal(err)
	}
	upstream := &http.Server{Handler: lab}
	go upstream.ServeTLS(listener, "/lab/server.crt", "/lab/server.key")
	defer upstream.Close()
	gateway := os.Getenv("GATEWAY_URL")
	if bin := os.Getenv("GATEWAY_BIN"); bin != "" {
		gateway = "http://127.0.0.1:18080/mcp"
		defer startGateway(t, bin, "/lab/gateway.yaml")()
	}
	ready(t, gateway)
	caller := &client{url: gateway, key: "test-gw-a"}
	caller.open(t)
	check := checkUpstream(t, lab, caller)
	request(login("alice", true), "GET", "/v1/me", "", 401)
	a, b := login("alice", false), login("bob", false)
	var me struct{ UserID string }
	if err := json.Unmarshal([]byte(request(a, "GET", "/v1/me", "", 200)), &me); err != nil || me.UserID == "" {
		t.Fatal("missing owner")
	}
	if sqlite {
		provision := exec.Command(os.Getenv("BROKER_BIN"), "provision")
		provision.Env = cmd.Env
		provision.Stdin = strings.NewReader(fmt.Sprintf(`{"gatewayId":"lab","clientURI":"spiffe://lab/gateway","registrarUserId":%q,"targetId":"t","backend":"lab","service":"private","mode":"Personal"}`, me.UserID))
		if out, err := provision.CombinedOutput(); err != nil {
			t.Fatalf("provision: %v %s", err, out)
		}
	}
	owner := fmt.Sprintf(`{"ownerId":%q}`, me.UserID)
	const registration = "/v1/gateways/lab/keys/alice"
	request(b, "PUT", registration, owner, 403)
	request(a, "PUT", "/v1/gateways/other/keys/alice", owner, 403)
	request(a, "PUT", registration, owner, 204)
	request(a, "POST", "/v1/credentials", `{"targetId":"t","name":"abc","value":"private-token","ownerId":"other"}`, 400)
	request(a, "POST", "/v1/credentials", `{"targetId":"t","name":"a\u0000b","value":"private-token"}`, 400)
	request(a, "POST", "/v1/credentials", `{"targetId":"t\u0000","name":"abc","value":"private-token"}`, 400)
	if !sqlite {
		var staged int
		if err := s.DB.QueryRow(ctx, "SELECT count(*) FROM secret_objects").Scan(&staged); err != nil || staged != 0 {
			t.Fatal("invalid request reached secret staging")
		}
	}
	var created struct{ CredentialID string }
	if err := json.Unmarshal([]byte(request(a, "POST", "/v1/credentials", `{"targetId":"t","name":"primary","value":"private-token"}`, 201)), &created); err != nil || created.CredentialID == "" {
		t.Fatal("missing credential")
	}
	id := created.CredentialID
	if strings.Contains(request(b, "GET", "/v1/me", "", 200), id) {
		t.Fatal("cross-user metadata")
	}
	const binding = "/v1/bindings/lab/alice/t/echo"
	body := fmt.Sprintf(`{"credentialId":%q}`, id)
	request(b, "PUT", binding, body, 409)
	request(a, "PUT", "/v1/discovery-bindings/lab/alice/t", body, 409)
	if !sqlite {
		testDiscoveryManagement(t, s, request, a, b, lab)
	}
	check("echo", "")
	request(a, "PUT", "/v1/bindings/lab/alice/t/%20", body, 400)
	request(a, "PUT", binding, body, 204)
	if !strings.Contains(request(a, "GET", "/v1/me", "", 200), id) {
		t.Fatal("missing binding")
	}
	var second struct{ CredentialID string }
	if err := json.Unmarshal([]byte(request(a, "POST", "/v1/credentials", `{"targetId":"t","name":"other","value":"private-token-secondary"}`, 201)), &second); err != nil || second.CredentialID == "" {
		t.Fatal("missing second credential")
	}
	request(a, "PUT", "/v1/bindings/lab/alice/t/second", fmt.Sprintf(`{"credentialId":%q}`, second.CredentialID), 204)
	check("second", "Bearer private-token-secondary")
	if sqlite {
		request(a, "PUT", "/v1/bindings/lab/alice/t", fmt.Sprintf(`{"credentialId":%q,"operations":["echo","second"]}`, second.CredentialID), 204)
		check("echo", "Bearer private-token-secondary")
	} else {
		testBatchManagement(t, s, request, a, b, check, me.UserID, second.CredentialID)
	}
	request(a, "PUT", binding, body, 204)
	// Simulate an atomic projected Secret volume update during a live session.
	if file {
		replaceSecret(strings.Repeat("x", 32))
	} else {
		replaceSecret("invalid-lab-service-token")
	}
	request(http.DefaultClient, "GET", "/livez", "", 204)
	request(http.DefaultClient, "GET", "/readyz", "", 503)
	check("echo", "")
	if file {
		replaceSecret(master)
	} else {
		replaceSecret(limitedToken(t))
	}
	request(http.DefaultClient, "GET", "/readyz", "", 204)
	check("echo", "Bearer private-token")
	t.Log("Secret replacement: readiness 204/503/204, no stale fallback, same broker and MCP session")
	path := "/v1/credentials/" + id
	request(b, "POST", path+"/rotate", `{"value":"private-token-new","version":1}`, 409)
	check("echo", "Bearer private-token")
	request(a, "POST", path+"/rotate", `{"value":"private-token-new","version":1}`, 204)
	check("echo", "Bearer private-token-new")
	request(a, "DELETE", binding, "", 204)
	check("echo", "")
	request(a, "PUT", binding, body, 204)
	request(a, "POST", path+"/disable", "", 204)
	request(a, "PUT", "/v1/bindings/lab/alice/t", fmt.Sprintf(`{"credentialId":%q,"operations":["echo","second"]}`, id), 409)
	check("echo", "")
	request(a, "DELETE", path, "", 202)
	check("second", "Bearer private-token-secondary")
	request(a, "DELETE", registration, "", 204)
	request(a, "PUT", "/v1/bindings/lab/alice/t", fmt.Sprintf(`{"credentialId":%q,"operations":["echo","second"]}`, second.CredentialID), 409)
	check("second", "")
	request(a, "DELETE", "/v1/bindings/lab/alice/t", `{"operations":["second"]}`, 204)
	request(a, "POST", "/logout", "", 204)
	request(a, "GET", "/v1/me", "", 401)
	t.Log("OIDC → registration → binding → real gateway → broker → MCP, per-tool selection, rotation and revocation passed")
}

type managementRequest func(*http.Client, string, string, string, int) string

func testBatchManagement(t *testing.T, s broker.Store, request managementRequest, a, b *http.Client, check func(string, string), actor, credential string) {
	t.Helper()
	const path = "/v1/bindings/lab/alice/t"
	ops := []string{"echo", "zz_batch"}
	for i := len(ops); i < 100; i++ {
		ops = append(ops, fmt.Sprintf("%0256d", i))
	}
	names, _ := json.Marshal(ops)
	put := fmt.Sprintf(`{"credentialId":%q,"operations":%s}`, credential, names)
	remove := fmt.Sprintf(`{"operations":%s}`, names)
	audit := func(wantBound, wantRemoved int) {
		t.Helper()
		var bound, removed int
		err := s.DB.QueryRow(t.Context(), `SELECT
		 count(DISTINCT operation) FILTER(WHERE action='bind' AND credential_id=$1),
		 count(DISTINCT operation) FILTER(WHERE action='unbind' AND credential_id='')
		 FROM events WHERE gateway_id='lab' AND key_id='alice' AND target_id='t'
		 AND actor_id=$2 AND decision='committed' AND operation=ANY($3::text[])`, credential, actor, ops).Scan(&bound, &removed)
		if err != nil || bound != wantBound || removed != wantRemoved {
			t.Fatalf("unexpected binding audit: bound=%d removed=%d err=%v", bound, removed, err)
		}
	}
	request(http.DefaultClient, "PUT", path, put, 401)
	request(b, "PUT", path, put, 409)
	request(a, "PUT", "/v1/bindings/lab/alice/t2", put, 409)
	request(a, "DELETE", path, `{"operations":["echo","echo"]}`, 400)

	// Fail the last audit INSERT after earlier changes, including an upsert
	// of echo. Neither those changes nor their events may survive the error.
	if _, err := s.DB.Exec(t.Context(), "ALTER TABLE events ADD CONSTRAINT fail_batch CHECK (operation <> 'zz_batch')"); err != nil {
		t.Fatal(err)
	}
	request(a, "PUT", path, put, 503)
	if _, err := s.DB.Exec(t.Context(), "ALTER TABLE events DROP CONSTRAINT fail_batch"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.DB.QueryRow(t.Context(), "SELECT count(*) FROM bindings WHERE target_id='t' AND key_id='alice'").Scan(&count); err != nil || count != 2 {
		t.Fatalf("partial batch committed: count=%d err=%v", count, err)
	}
	check("echo", "Bearer private-token")
	audit(0, 0)

	request(a, "PUT", path, put, 204)
	check("echo", "Bearer private-token-secondary")
	request(b, "DELETE", path, remove, 409)
	request(a, "DELETE", path, `{"operations":["echo","missing"]}`, 409)
	check("echo", "Bearer private-token-secondary")
	audit(100, 0)
	request(a, "DELETE", path, remove, 204)
	check("echo", "")
	check("second", "Bearer private-token-secondary")
	audit(100, 100)
	t.Log("batch binding: 100 operations, rollback on missing binding and failed audit, per-tool events and same-session gateway checks passed")
}

func testDiscoveryManagement(t *testing.T, s broker.Store, request managementRequest, a, b *http.Client, upstream *lab) {
	t.Helper()
	if _, err := s.DB.Exec(t.Context(), `INSERT INTO targets(id,gateway_id,backend,service,mode,discovery_enabled)
	 VALUES ('fc','lab','firecrawl-only','firecrawl','Personal',true)`); err != nil {
		t.Fatal(err)
	}
	type binding struct{ GatewayID, KeyID, TargetID, CredentialID string }
	type profile struct {
		UserID  string
		Targets []struct {
			TargetID         string
			DiscoveryEnabled bool
		}
		DiscoveryBindings []binding
	}
	me := func(c *http.Client) profile {
		t.Helper()
		var p profile
		if err := json.Unmarshal([]byte(request(c, "GET", "/v1/me", "", 200)), &p); err != nil || p.UserID == "" || p.DiscoveryBindings == nil {
			t.Fatal("invalid discovery metadata")
		}
		return p
	}
	const bobRegistration = "/v1/gateways/lab/keys/bob"
	request(a, "PUT", bobRegistration, fmt.Sprintf(`{"ownerId":%q}`, me(b).UserID), 204)
	var enabled []string
	for _, target := range me(a).Targets {
		if target.DiscoveryEnabled {
			enabled = append(enabled, target.TargetID)
		}
	}
	if len(enabled) != 1 || enabled[0] != "fc" {
		t.Fatal("unexpected discovery targets")
	}
	create := func(c *http.Client, name string) string {
		t.Helper()
		body := fmt.Sprintf(`{"targetId":"fc","name":%q,"value":"fc-private-token-%s"}`, name, name)
		var result struct{ CredentialID string }
		if err := json.Unmarshal([]byte(request(c, "POST", "/v1/credentials", body, 201)), &result); err != nil || result.CredentialID == "" {
			t.Fatal("missing discovery credential")
		}
		return result.CredentialID
	}
	bind := func(id string) string { return fmt.Sprintf(`{"credentialId":%q}`, id) }
	const aliceList = "/v1/discovery-bindings/lab/alice/fc"
	const bobList = "/v1/discovery-bindings/lab/bob/fc"
	aliceID, bobID := create(a, "alice"), create(b, "bob")
	request(a, "PUT", aliceList, `{"credentialId":"invalid"}`, 400)
	request(b, "PUT", bobList, bind(aliceID), 409)
	request(b, "PUT", aliceList, bind(bobID), 409)
	request(a, "PUT", aliceList, bind(aliceID), 204)
	request(b, "DELETE", aliceList, "", 409)
	got := me(a).DiscoveryBindings
	if len(got) != 1 || got[0] != (binding{"lab", "alice", "fc", aliceID}) || len(me(b).DiscoveryBindings) != 0 {
		t.Fatal("discovery metadata isolation failed")
	}

	url := os.Getenv("DISCOVERY_URL")
	if os.Getenv("GATEWAY_BIN") != "" {
		url = "http://127.0.0.1:18082/mcp"
	}
	if url == "" {
		t.Fatal("missing dedicated gateway URL")
	}
	ready(t, url)
	alice := &client{url: url, key: "test-gw-a"}
	if _, err := alice.send("initialize", initParams()); err != nil || alice.sid == "" {
		t.Fatal("dedicated initialization failed")
	}
	if _, err := alice.send("notifications/initialized", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	bob := &client{url: url, key: "test-gw-b", sid: alice.sid}
	upstream.mu.Lock()
	upstream.listAuth = map[string]string{}
	before := upstream.list
	upstream.mu.Unlock()
	list := func(c *client, want string) {
		t.Helper()
		body, err := c.send("tools/list", map[string]any{})
		if err != nil || strings.Contains(body, "private-token") {
			t.Fatal("invalid discovery response")
		}
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		if want == "" {
			if !strings.Contains(body, "credential use denied") || strings.Contains(body, "inputSchema") || upstream.list != before {
				t.Fatal("unbound discovery returned a catalog or reached the upstream")
			}
		} else {
			before++
			if upstream.list != before || upstream.listAuth["/discovery"] != "Bearer fc-private-token-"+want || catalog(t, body, "firecrawl_")["echo"] == nil {
				t.Fatal("wrong discovery identity or catalog")
			}
		}
		if len(upstream.errors) != 0 {
			t.Fatal(upstream.errors)
		}
	}
	call := func(allowed bool) {
		t.Helper()
		marker := fmt.Sprint("dedicated-", alice.id.Load())
		body, err := alice.send("tools/call", map[string]any{"name": "firecrawl_echo", "arguments": map[string]string{"marker": marker}})
		if err != nil || strings.Contains(body, "private-token") {
			t.Fatal("invalid dedicated call response")
		}
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		hits := upstream.calls[marker]
		if allowed {
			if len(hits) != 1 || hits[0] != "/discovery/echo Bearer fc-private-token-call" || !strings.Contains(body, `"ok"`) {
				t.Fatal("call did not use its own credential")
			}
		} else if len(hits) != 0 || !strings.Contains(body, "credential use denied") {
			t.Fatal("discovery granted call permission")
		}
	}
	list(alice, "alice")
	list(bob, "")
	call(false)
	request(b, "PUT", bobList, bind(bobID), 204)
	list(bob, "bob")
	list(alice, "alice")
	// Even an operation named tools/list must never replace discovery access.
	const calls = "/v1/bindings/lab/alice/fc"
	batch := func(id string) string {
		return fmt.Sprintf(`{"credentialId":%q,"operations":["tools/list","echo"]}`, id)
	}
	request(a, "PUT", calls, batch(bobID), 409)
	request(b, "PUT", calls, batch(bobID), 409)
	request(a, "PUT", calls, batch(create(a, "call")), 204)
	call(true)
	request(a, "POST", "/v1/credentials/"+aliceID+"/rotate", `{"value":"fc-private-token-rotated","version":1}`, 204)
	list(alice, "rotated")
	list(bob, "bob")
	request(a, "DELETE", aliceList, "", 204)
	if len(me(a).DiscoveryBindings) != 0 {
		t.Fatal("discovery binding still visible after removal")
	}
	list(alice, "")
	call(true)
	request(a, "PUT", aliceList, bind(aliceID), 204)
	request(a, "POST", "/v1/credentials/"+aliceID+"/disable", "", 204)
	list(alice, "")
	request(a, "DELETE", "/v1/credentials/"+aliceID, "", 202)
	if len(me(a).DiscoveryBindings) != 0 {
		t.Fatal("deleted credential still bound")
	}
	request(a, "DELETE", bobRegistration, "", 204)
	list(bob, "")
	call(true)
	var allowed, denied int
	if err := s.DB.QueryRow(t.Context(), `SELECT count(*) FILTER(WHERE decision='allow'),count(*) FILTER(WHERE decision='no_active_binding')
	FROM events WHERE action='check_discovery' AND target_id='fc' AND request_id<>''`).Scan(&allowed, &denied); err != nil || allowed != 5 || denied != 4 {
		t.Fatalf("unexpected discovery audit: allowed=%d denied=%d", allowed, denied)
	}
	t.Log("dedicated gateway: same session, two identities, independent discovery and call bindings, rotation and revocation passed")
}

func checkUpstream(t *testing.T, lab *lab, caller *client) func(tool, want string) {
	return func(tool, want string) {
		t.Helper()
		marker := fmt.Sprint("managed-", caller.id.Load())
		body, err := caller.send("tools/call", map[string]any{"name": "private_" + tool, "arguments": map[string]string{"marker": marker}})
		if err != nil || strings.Contains(body, "private-token") || strings.Contains(body, "fixture-local") {
			t.Fatal("unexpected gateway response")
		}
		lab.mu.Lock()
		defer lab.mu.Unlock()
		hits := lab.calls[marker]
		if want == "" {
			if len(hits) != 0 || !strings.Contains(body, "credential use denied") {
				t.Fatal("expected broker denial without forwarding")
			}
		} else if len(hits) != 1 || hits[0] != "/private/"+tool+" "+want || !strings.Contains(body, `"ok"`) {
			t.Fatal("incorrect upstream credential")
		}
		if len(lab.errors) != 0 {
			t.Fatal(lab.errors)
		}
	}
}
