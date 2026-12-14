package integration

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"cred-broker/internal/agentgateway"
	"cred-broker/internal/broker"
)

// The cutover probe sends one request at a time. Consume all observations so
// a retry to the same path cannot hide the first Authorization header.
func (l *lab) cutoverHeader(method string) (string, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lists, headers, calls := l.list, l.listAuth, l.calls
	l.list, l.listAuth, l.calls = 0, map[string]string{}, map[string][]string{}
	if lists == 0 && len(calls) == 0 {
		return "", false, nil
	}
	if method == "tools/list" && lists == 1 && len(calls) == 0 {
		if value, ok := headers["/discovery"]; ok {
			return value, true, nil
		}
	}
	if method == "tools/call" && lists == 0 && len(calls) == 1 && len(calls["cutover"]) == 1 {
		if value, ok := strings.CutPrefix(calls["cutover"][0], "/discovery/echo "); ok {
			return value, true, nil
		}
	}
	return "", false, fmt.Errorf("unexpected upstream count or path for %s", method)
}

func TestCutoverDiscovery(t *testing.T) {
	for _, tc := range []struct {
		lists int
		path  string
		valid bool
	}{
		{1, "/discovery", true},
		{2, "/discovery", false},
		{1, "/other", false},
	} {
		l := &lab{list: tc.lists, listAuth: map[string]string{tc.path: "test"}}
		value, reached, err := l.cutoverHeader("tools/list")
		if (err == nil) != tc.valid || (tc.valid && (!reached || value != "test")) {
			t.Errorf("lists=%d path=%s: reached=%t err=%v", tc.lists, tc.path, reached, err)
		}
		if _, reached, err := l.cutoverHeader("tools/list"); reached || err != nil {
			t.Fatal("previous discovery was counted again")
		}
	}
}

// The host holds the Kubernetes credentials. The probe keeps the same mock
// upstream, broker, accounts and MCP session IDs alive through both changes.
func TestOKDCutover(t *testing.T) {
	if os.Getenv("OKD_CUTOVER") != "1" {
		t.Skip("run make okd")
	}
	url := os.Getenv("DISCOVERY_URL")
	s := labStore(t)
	ctx := t.Context()
	if _, err := s.DB.Exec(ctx, `UPDATE targets SET backend='firecrawl-only',service='firecrawl',discovery_enabled=true WHERE id='t'`); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"alice", "bob"} {
		a := provision(t, s, subject)
		if _, err := s.Put(ctx, a, "", "fc-private-token-"+subject, 1); err != nil {
			t.Fatal(err)
		}
		a.Operation = ""
		if err := s.BindDiscovery(ctx, a, false); err != nil {
			t.Fatal(err)
		}
	}
	mock := &lab{calls: map[string][]string{}, listAuth: map[string]string{}, legacyInit: true}
	startMockUpstream(t, "0.0.0.0", mock)
	startExtMCP(t, "0.0.0.0", &agentgateway.Server{Broker: broker.Broker{Registry: s, Secrets: s.Secrets}})
	ready(t, url)

	advance := func(step string) {
		t.Helper()
		fmt.Println("cutover:" + step)
		for range 1200 {
			if _, err := os.Stat("/work/" + step); err == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("host did not confirm %s", step)
	}
	open := func(key string) *client {
		t.Helper()
		c := &client{url: url, key: key}
		if _, err := c.send("initialize", initParams()); err != nil || c.sid == "" {
			t.Fatal("cutover initialization failed")
		}
		if _, err := c.send("notifications/initialized", map[string]any{}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	// A blocked session must receive an explicit rejection. Network errors
	// or unobserved upstream calls cannot count as successful isolation.
	observe := func(c *client, method string) string {
		t.Helper()
		params := map[string]any{}
		if method == "tools/call" {
			params = map[string]any{"name": "firecrawl_echo", "arguments": map[string]string{"marker": "cutover"}}
		}
		body, err := c.send(method, params)
		if err != nil || strings.Contains(body, "legacy-static") || strings.Contains(body, "private-token") {
			t.Fatal("cutover transport error or exposed credential")
		}
		value, reached, err := mock.cutoverHeader(method)
		if err != nil {
			t.Fatal(err)
		}
		if !reached {
			code := c.status.Load()
			if sessionRejected(code, body) {
				return "blocked"
			}
			t.Fatalf("unexplained %s failure, HTTP %d", method, code)
		}
		if c.status.Load() != http.StatusOK || (method == "tools/list" && !strings.Contains(body, "firecrawl_echo")) || (method == "tools/call" && !strings.Contains(body, `"ok"`)) {
			t.Fatal("upstream result missing")
		}
		switch value {
		case "Bearer legacy-static":
			return "static"
		case "Bearer fc-private-token-alice":
			return "alice"
		case "Bearer fc-private-token-bob":
			return "bob"
		default:
			t.Fatalf("unexpected %s authorization", method)
			return ""
		}
	}
	verify := func(c *client, want string, allowBlocked bool) {
		t.Helper()
		for _, method := range []string{"tools/list", "tools/call"} {
			got := observe(c, method)
			if got != want && !(allowBlocked && got == "blocked") {
				t.Fatalf("%s: got %s, want %s", method, got, want)
			}
			if allowBlocked {
				t.Logf("restore as %s: %s=%s HTTP %d", want, method, got, c.status.Load())
			}
		}
	}
	awaitFresh := func(want string) *client {
		t.Helper()
		for range 30 {
			c := open("test-gw-a")
			if observe(c, "tools/list") == want {
				verify(c, want, false)
				return c
			}
			time.Sleep(300 * time.Millisecond)
		}
		t.Fatalf("did not observe %s on fresh session", want)
		return nil
	}
	old := awaitFresh("static")
	advance("remove-static")
	fresh := awaitFresh("alice")
	verify(&client{url: url, key: "test-gw-b", sid: fresh.sid}, "bob", false)
	for _, method := range []string{"tools/list", "tools/call"} {
		got := observe(old, method)
		if got == "bob" {
			t.Fatal("wrong user on old session")
		}
		t.Logf("hot reload: fresh=personal, old %s=%s", method, got)
	}
	mock.mu.Lock()
	mock.legacyInit = false
	mock.mu.Unlock()
	advance("restart")
	ready(t, url)
	verify(open("test-gw-a"), "alice", false)
	verify(open("test-gw-b"), "bob", false)
	verify(&client{url: url, key: "test-gw-b", sid: old.sid}, "bob", true)
	verify(fresh, "alice", true)
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if len(mock.errors) > 0 {
		t.Fatal(mock.errors)
	}
	t.Log("new sessions used both personal bindings, no static auth after gateway replacement")
}
