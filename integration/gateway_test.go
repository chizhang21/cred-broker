package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cred-broker/internal/agentgateway"
	"cred-broker/internal/broker"
	"cred-broker/internal/transport"

	agw "github.com/agentgateway/agentgateway/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

type lab struct {
	agw.UnimplementedExtMcpServer
	real       *agentgateway.Server
	mu         sync.Mutex
	calls      map[string][]string
	checks     map[string]int
	init, list int
	listAuth   map[string]string // synthetic upstream observations, keyed by path
	legacyInit bool              // static auth is expected only in the cutover control
	errors     []string
}

func (l *lab) fault(msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, msg)
}

func (l *lab) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	var msg struct {
		ID     any
		Method string
		Params struct {
			Name      string
			Arguments struct{ Marker string }
		}
	}
	if json.NewDecoder(r.Body).Decode(&msg) != nil {
		w.WriteHeader(400)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	auth := r.Header.Values("Authorization")
	if msg.Method == "tools/list" && l.listAuth != nil {
		l.listAuth[r.URL.Path] = strings.Join(auth, ",")
	} else if msg.Method != "tools/call" && len(auth) != 0 &&
		!(l.legacyInit && len(auth) == 1 && auth[0] == "Bearer legacy-static") {
		l.errors = append(l.errors, "unexpected Authorization on "+msg.Method)
	}
	if len(r.Header.Values("X-Api-Key")) != 0 || len(r.Header.Values("X-Firecrawl-API-Key")) != 0 ||
		r.Header.Get("Cookie") != "" {
		l.errors = append(l.errors, "unexpected credential on "+msg.Method)
	}
	var result any
	switch msg.Method {
	case "initialize":
		l.init++
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "lab", "version": "1"}}
	case "tools/list":
		l.list++
		var tools []any
		for _, name := range []string{"echo", "second", "empty", "invalid", "removed", "duplicate", "slow", "unbound", "denied"} {
			tools = append(tools, map[string]any{"name": name, "inputSchema": map[string]any{"type": "object"}})
		}
		result = map[string]any{"tools": tools}
	case "tools/call":
		marker := msg.Params.Arguments.Marker
		l.calls[marker] = append(l.calls[marker], r.URL.Path+"/"+msg.Params.Name+" "+strings.Join(r.Header.Values("Authorization"), ","))
		result = map[string]any{"content": []any{map[string]string{"type": "text", "text": "ok"}}}
	default:
		w.WriteHeader(202)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
}

func (l *lab) CheckRequest(ctx context.Context, r *agw.McpRequest) (*agw.McpRequestResult, error) {
	if agentgateway.ClientURI(ctx) != "spiffe://lab/gateway" {
		return nil, status.Error(codes.PermissionDenied, "unregistered")
	}
	var p struct {
		Name      string
		Arguments struct{ Marker string }
	}
	if r.Method != "tools/call" || len(r.ServiceNames) != 1 || json.Unmarshal(r.McpRequest, &p) != nil || r.MetadataContext.GetFields()["backend"].GetStringValue() != "lab" {
		l.fault("unexpected guardrail request")
		return nil, status.Error(codes.InvalidArgument, "invalid")
	}
	for _, h := range r.Headers {
		if h.Key != "x-request-id" {
			l.fault("unexpected header at broker")
		}
	}
	key := r.MetadataContext.GetFields()["keyId"].GetStringValue()
	l.mu.Lock()
	l.checks[p.Arguments.Marker]++
	l.mu.Unlock()
	if l.real != nil && (p.Name == "echo" || p.Name == "unbound" || p.Name == "denied") {
		return l.real.CheckRequest(ctx, r)
	}
	deny := &agw.McpRequestResult{Result: &agw.McpRequestResult_Error{Error: &agw.AuthorizationError{Code: agw.AuthorizationError_PERMISSION_DENIED, Reason: "denied"}}}
	pass := &agw.McpRequestResult{Result: &agw.McpRequestResult_Pass{Pass: &agw.Pass{}}}
	if r.ServiceNames[0] == "public" {
		return pass, nil
	}
	if r.ServiceNames[0] != "private" || (key != "alice" && key != "bob") || p.Name == "unbound" {
		return deny, nil
	}
	v := "Bearer fixture-" + key
	switch p.Name {
	case "empty":
		return pass, nil
	case "invalid":
		v = "invalid\nheader"
	case "slow":
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(4 * time.Second):
		}
	}
	pass.HeaderMutation = &agw.HeaderMutation{Set: []*agw.McpHeader{{Key: "authorization", Value: []byte(v)}}}
	if p.Name == "duplicate" {
		pass.HeaderMutation.Set = append(pass.HeaderMutation.Set, &agw.McpHeader{Key: "authorization", Value: []byte("Bearer second")})
	}
	if p.Name == "removed" {
		pass.HeaderMutation.Remove = []string{"authorization"}
	}
	return pass, nil
}

type client struct {
	url, key, sid string
	id            atomic.Int64
	status        atomic.Int32
}

func (c *client) send(method string, params any) (string, error) {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+c.key)
	h.Add("X-Api-Key", "untrusted1")
	h.Add("X-Api-Key", "untrusted2")
	h.Add("X-Firecrawl-API-Key", "fc-lab-untrusted-a")
	h.Add("X-Firecrawl-API-Key", "fc-lab-untrusted-b")
	h.Set("X-Key-Id", "bob")
	if method == "tools/call" {
		if marker := params.(map[string]any)["arguments"].(map[string]string)["marker"]; marker != "" {
			h.Set("X-Request-Id", marker)
		}
	}
	h.Set("Cookie", "session=untrusted")
	return c.post(method, params, h)
}

func (c *client) post(method string, params any, headers http.Header) (string, error) {
	payload := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if !strings.HasPrefix(method, "notifications/") {
		payload["id"] = c.id.Add(1)
	}
	msg, _ := json.Marshal(payload)
	req, err := http.NewRequest("POST", c.url, bytes.NewReader(msg))
	if err != nil {
		return "", err
	}
	req.Header = headers
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.sid != "" {
		req.Header.Set("Mcp-Session-Id", c.sid)
	}
	if method != "initialize" {
		req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	}
	hc := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	c.status.Store(int32(resp.StatusCode))
	if method == "notifications/initialized" && resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("initialized notification returned HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if method == "initialize" {
		c.sid = resp.Header.Get("Mcp-Session-Id")
	}
	return string(b), nil
}

func initParams() map[string]any {
	return map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "cred-broker-probe", "version": "1"}}
}

func (c *client) open(t *testing.T) {
	t.Helper()
	init, err := c.send("initialize", initParams())
	if err != nil || !strings.Contains(init, "protocolVersion") {
		t.Fatalf("initialize %v %s", err, init)
	}
	list, err := c.send("tools/list", map[string]any{})
	if err != nil || !strings.Contains(list, "echo") {
		t.Fatalf("list %v %s", err, list)
	}
}

func startMockUpstream(t *testing.T, addr string, handler http.Handler) {
	t.Helper()
	hl, err := net.Listen("tcp", addr+":18081")
	if err != nil {
		t.Fatal(err)
	}
	upstream := &http.Server{Handler: handler}
	go upstream.ServeTLS(hl, "/lab/server.crt", "/lab/server.key")
	t.Cleanup(func() { upstream.Close() })
}

func startExtMCP(t *testing.T, addr string, service agw.ExtMcpServer) {
	t.Helper()
	gl, err := net.Listen("tcp", addr+":9443")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gl.Close() })
	cfg, err := transport.ServerTLS("/lab/server.crt", "/lab/server.key", "/lab/ca.crt")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)))
	agw.RegisterExtMcpServer(gs, service)
	go gs.Serve(gl)
	t.Cleanup(gs.Stop)
}

func TestGateway(t *testing.T) {
	bin, url := os.Getenv("GATEWAY_BIN"), os.Getenv("GATEWAY_URL")
	if bin == "" && url == "" {
		t.Skip("run make poc")
	}
	l := &lab{calls: map[string][]string{}, checks: map[string]int{}}
	var store broker.Store
	var alice broker.Change
	if os.Getenv("BROKER_LAB") == "1" {
		store = labStore(t)
		alice = provision(t, store, "alice")
		provision(t, store, "bob")
		extra := alice
		extra.Operation = "denied"
		if err := store.Bind(t.Context(), extra, false); err != nil {
			t.Fatal(err)
		}
		l.real = &agentgateway.Server{Broker: broker.Broker{Registry: store, Secrets: store.Secrets}}
	}
	addr := "127.0.0.1"
	if url != "" {
		addr = "0.0.0.0"
	}
	startMockUpstream(t, addr, l)
	startExtMCP(t, addr, l)
	if bin != "" {
		url = "http://127.0.0.1:18080/mcp"
		if os.Getenv("GATEWAY_POC") == "1" {
			t.Run("migration", func(t *testing.T) { migration(t, l, bin, url) })
		}
		stop := startGateway(t, bin, "/lab/gateway.yaml")
		defer stop()
	}
	ready(t, url)
	a := &client{url: url, key: "test-gw-a"}
	b := &client{url: url, key: "test-gw-b"}
	a.open(t)
	b.open(t)
	if a.sid == "" || b.sid == "" || a.sid == b.sid {
		t.Fatal("expected independent sessions")
	}
	call := func(t *testing.T, c *client, target, tool, marker, want string) {
		t.Helper()
		body, err := c.send("tools/call", map[string]any{"name": target + "_" + tool, "arguments": map[string]string{"marker": marker}})
		if err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(body, "fixture-") || strings.Contains(body, "test-gw-") {
			t.Error("credential in response")
			return
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		hits := l.calls[marker]
		if l.checks[marker] != 1 {
			t.Errorf("%s: checks=%d body=%s", marker, l.checks[marker], body)
			return
		}
		if want == "deny" {
			if len(hits) != 0 || !(strings.Contains(body, `"error"`) || strings.Contains(body, `"isError":true`)) {
				t.Errorf("%s: expected denial, upstream calls %d, response %s", marker, len(hits), body)
			}
			return
		}
		if len(hits) != 1 || hits[0] != "/"+target+"/"+tool+" "+want || !strings.Contains(body, `"ok"`) {
			t.Errorf("%s: wrong upstream result (%d hits), response %s", marker, len(hits), body)
		}
	}
	call(t, a, "private", "echo", "baseline", "Bearer fixture-alice")
	if t.Failed() {
		return
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() { call(t, a, "private", "echo", fmt.Sprint("a", i), "Bearer fixture-alice") })
		wg.Go(func() { call(t, b, "private", "echo", fmt.Sprint("b", i), "Bearer fixture-bob") })
	}
	wg.Wait()
	t.Log("concurrent requests complete")
	call(t, &client{url: url, key: b.key, sid: a.sid}, "private", "echo", "shared-session", "Bearer fixture-bob")
	call(t, a, "public", "echo", "public", "")
	call(t, a, "unknown", "echo", "unknown", "deny")
	missing := &client{url: url, key: "test-gw-missing"}
	missing.open(t)
	call(t, missing, "private", "echo", "missing", "deny")
	for _, tool := range []string{"empty", "invalid", "removed", "duplicate", "unbound", "denied", "slow"} {
		t.Run(tool, func(t *testing.T) { call(t, a, "private", tool, tool, "deny") })
	}
	if l.real != nil {
		var allowed int
		if err := store.DB.QueryRow(t.Context(), "SELECT count(*) FROM events WHERE operation='denied' AND decision='allow' AND request_id='denied'").Scan(&allowed); err != nil || allowed != 1 {
			t.Fatal("missing broker allow before gateway refusal")
		}
		if _, err := store.Put(t.Context(), alice, "", "rotated", 1); err != nil {
			t.Fatal(err)
		}
		call(t, a, "private", "echo", "rotation", "Bearer rotated")
		if err := store.Disable(t.Context(), alice, false); err != nil {
			t.Fatal(err)
		}
		call(t, a, "private", "echo", "disabled", "deny")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	t.Logf("upstream initialize=%d list=%d distinct calls=%d", l.init, l.list, len(l.calls))
	if l.init == 0 || l.list == 0 || len(l.errors) != 0 {
		t.Errorf("upstream errors %v", l.errors)
	}
}

func startGateway(t *testing.T, bin, config string, sensitive ...string) func() {
	t.Helper()
	var logs bytes.Buffer
	cmd := exec.Command(bin, "-f", config)
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		cmd.Process.Kill()
		cmd.Wait()
		for _, value := range sensitive {
			if value != "" && bytes.Contains(logs.Bytes(), []byte(value)) {
				t.Error("sensitive data in gateway log")
			}
		}
		if strings.Contains(logs.String(), "fixture-") || strings.Contains(logs.String(), "test-gw-") || strings.Contains(logs.String(), "legacy-static") || strings.Contains(logs.String(), "private-token") {
			t.Error("credential in gateway log")
		}
	})
	t.Cleanup(stop)
	return stop
}

func ready(t *testing.T, url string) {
	t.Helper()
	httpClient := http.Client{Timeout: time.Second}
	for range 150 {
		res, err := httpClient.Get(url)
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 401 || res.StatusCode == 403 {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("gateway did not require authentication")
}

// An empty upstream log alone cannot distinguish a refused session from an
// outage or a cached success. Agentgateway can return JSON-RPC over HTTP or SSE.
func sessionRejected(status int32, body string) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	case http.StatusOK:
		var reply struct {
			JSONRPC string
			Error   *struct {
				Code    *int
				Message string
			}
			Result json.RawMessage
		}
		return json.Unmarshal(rpcData(body), &reply) == nil && reply.JSONRPC == "2.0" &&
			reply.Result == nil && reply.Error != nil && reply.Error.Code != nil && reply.Error.Message != ""
	default:
		return false
	}
}

func TestSessionRejected(t *testing.T) {
	const refused = `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"session expired"}}`
	const success = `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"error","inputSchema":{"properties":{"error":{}}}}]}}`
	for _, tc := range []struct {
		status int32
		body   string
		want   bool
	}{
		{404, "", true},
		{200, refused, true},
		{200, "event: message\r\ndata: " + refused + "\r\n\r\n", true},
		{503, refused, false},
		{200, "", false},
		{200, success, false},
		{200, "data: " + success + "\n\n", false},
		{200, `{"jsonrpc":"2.0","id":1,"error":null}`, false},
		{200, `{"jsonrpc":"2.0","id":1,"result":{"isError":true}}`, false},
	} {
		if got := sessionRejected(tc.status, tc.body); got != tc.want {
			t.Errorf("HTTP %d %q: rejected=%t, want %t", tc.status, tc.body, got, tc.want)
		}
	}
}

// This negative control deliberately combines conflicting policies in an
// isolated container. A guardrail alone cannot prove the final outgoing value.
func migration(t *testing.T, l *lab, bin, url string) {
	clean, err := os.ReadFile("/lab/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	conflict := strings.Replace(string(clean), "              backendTLS: {root:", "              backendAuth: {key: legacy-static}\n              backendTLS: {root:", 1)
	path := t.TempDir() + "/test.yaml"
	write := func(b []byte) {
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write([]byte(conflict))
	stop := startGateway(t, bin, path)
	ready(t, url)
	newClient := func() *client { c := &client{url: url, key: "test-gw-a"}; c.open(t); return c }
	observe := func(c *client) string {
		body, err := c.send("tools/call", map[string]any{"name": "private_echo", "arguments": map[string]string{"marker": "migration"}})
		if err != nil {
			t.Fatal(err)
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		hits := l.calls["migration"]
		delete(l.calls, "migration")
		delete(l.checks, "migration")
		if len(hits) == 0 {
			if !sessionRejected(c.status.Load(), body) {
				t.Fatalf("no upstream call or explicit rejection, HTTP %d", c.status.Load())
			}
			return "blocked"
		}
		if len(hits) == 1 {
			switch hits[0] {
			case "/private/echo Bearer legacy-static":
				return "static"
			case "/private/echo Bearer fixture-alice":
				return "personal"
			}
		}
		return "unexpected"
	}
	old := newClient()
	if v := observe(old); v != "static" {
		t.Fatalf("control expected a later static override, got %s", v)
	}
	write(clean)
	var current string
	for range 25 {
		time.Sleep(200 * time.Millisecond)
		current = observe(newClient())
		if current == "personal" {
			break
		}
	}
	if current != "personal" {
		t.Fatalf("new session after reload: %s", current)
	}
	before := observe(old)
	stop()
	defer startGateway(t, bin, path)()
	ready(t, url)
	after := observe(old)
	t.Logf("after reload new=%s reused=%s, after restart restored=%s", current, before, after)
	if after != "personal" && after != "blocked" {
		t.Fatal("stale authentication after restart")
	}
	if observe(newClient()) != "personal" {
		t.Fatal("new session failed after restart")
	}
	l.mu.Lock()
	// The negative control deliberately authenticates discovery with a static key.
	l.init, l.list, l.errors = 0, 0, nil
	l.mu.Unlock()
}
