package integration

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"cred-broker/internal/agentgateway"
	"cred-broker/internal/broker"
)

//go:embed testdata/firecrawl.yaml
var discoveryConfig string

// The live test runs the production adapter and Broker. Keep the single
// authorized credential in memory, outside both persistent stores.
type discoveryProbe struct {
	broker.SecretStore
	key             string
	usage           bool
	allowed, denied atomic.Int32
}

func (p *discoveryProbe) Lookup(_ context.Context, c broker.Call) (broker.Selection, error) {
	if c.ClientURI != "spiffe://lab/gateway" || c.Backend != "firecrawl-only" || c.Service != "firecrawl" || c.KeyID != "alice" {
		return broker.Selection{}, nil
	}
	if !c.Discovery && !(p.usage && c.Operation == "firecrawl_credit_usage") {
		return broker.Selection{}, nil
	}
	return broker.Selection{GatewayID: "lab", TargetID: "fc", Mode: "Personal", DiscoveryEnabled: true, OwnerID: "alice", CredentialID: "live", Ref: "memory"}, nil
}

func (p *discoveryProbe) Read(_ context.Context, ref string) (string, error) {
	if ref != "memory" {
		return "", broker.ErrDenied
	}
	return p.key, nil
}

func (p *discoveryProbe) Record(_ context.Context, _ broker.Call, _ broker.Selection, reason string) error {
	if reason == "allow" {
		p.allowed.Add(1)
	} else {
		p.denied.Add(1)
	}
	return nil
}

// The hosted endpoint returns a JSON response or a single SSE data line.
func rpcData(body string) []byte {
	for line := range strings.Lines(body) {
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			return []byte(data)
		}
	}
	return []byte(body)
}

// Check the presence and type of the balance, never print or persist its value.
func usageOK(body string) bool {
	var msg struct {
		Error  json.RawMessage
		Result struct {
			IsError           bool
			StructuredContent struct{ RemainingCredits *float64 }
			Content           []struct{ Type, Text string }
		}
	}
	if json.Unmarshal(rpcData(body), &msg) != nil || msg.Error != nil || msg.Result.IsError {
		return false
	}
	if msg.Result.StructuredContent.RemainingCredits != nil {
		return true
	}
	for _, item := range msg.Result.Content {
		var balance struct{ RemainingCredits *float64 }
		if item.Type == "text" && json.Unmarshal([]byte(item.Text), &balance) == nil && balance.RemainingCredits != nil {
			return true
		}
	}
	return false
}

// Fail if the endpoint starts paginating, so a partial directory cannot silently pass.
func catalog(t *testing.T, body, prefix string) map[string]any {
	t.Helper()
	var msg struct {
		Result struct {
			Tools []struct {
				Name        string
				InputSchema map[string]any
			}
			NextCursor string
		}
	}
	if json.Unmarshal(rpcData(body), &msg) != nil || len(msg.Result.Tools) == 0 || msg.Result.NextCursor != "" {
		t.Fatal("expected a complete single-page tools/list result")
	}
	out := make(map[string]any)
	for _, tool := range msg.Result.Tools {
		name, ok := strings.CutPrefix(tool.Name, prefix)
		if !ok || name == "" || out[name] != nil || tool.InputSchema == nil {
			t.Fatal("invalid tool name, duplicate or missing schema")
		}
		out[name] = tool.InputSchema
	}
	return out
}

func TestFirecrawlCatalog(t *testing.T) {
	if os.Getenv("FIRECRAWL_LIVE") != "1" {
		t.Skip("opt-in via hack/firecrawl.sh")
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	decoded, decodeErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	key := strings.TrimPrefix(strings.TrimSpace(string(decoded)), "Bearer ")
	if err != nil || len(raw) == 4096 || decodeErr != nil || !regexp.MustCompile(`^fc-[A-Za-z0-9._~-]+$`).MatchString(key) {
		t.Fatal("expected a base64 Firecrawl credential on stdin")
	}
	empty := map[string]any{}
	direct := &client{url: "https://mcp.firecrawl.dev/v2/mcp"}
	request := func(method string, params any, h http.Header) string {
		t.Helper()
		body, err := direct.post(method, params, h)
		if err != nil || strings.Contains(body, key) {
			t.Fatalf("official %s failed or leaked credential", method)
		}
		return body
	}
	if !strings.Contains(request("initialize", initParams(), http.Header{}), "protocolVersion") {
		t.Fatal("anonymous initialization failed")
	}
	request("notifications/initialized", empty, http.Header{})
	anonymous := catalog(t, request("tools/list", empty, http.Header{}), "")
	full := catalog(t, request("tools/list", empty, http.Header{"Authorization": {"Bearer " + key}}), "")
	if len(full) <= len(anonymous) || full["firecrawl_credit_usage"] == nil || anonymous["firecrawl_credit_usage"] != nil {
		t.Fatal("official catalog visibility changed, review the experiment")
	}
	t.Logf("direct anonymous=%d authenticated=%d", len(anonymous), len(full))

	probe := &discoveryProbe{key: key, usage: os.Getenv("FIRECRAWL_USAGE") == "1"}
	startExtMCP(t, "127.0.0.1", &agentgateway.Server{Broker: broker.Broker{Registry: probe, Secrets: probe}})

	alice, bob := rand.Text(), rand.Text()
	path := t.TempDir() + "/gateway.yaml"
	conf := strings.NewReplacer("__ALICE__", alice, "__BOB__", bob).Replace(discoveryConfig)
	if err := os.WriteFile(path, []byte(conf), 0600); err != nil {
		t.Fatal(err)
	}
	defer startGateway(t, "/app/agentgateway", path, key, alice, bob)()
	c := &client{url: "http://127.0.0.1:18080/mcp", key: alice}
	ready(t, c.url)
	viaGateway := func(caller *client, method string, params any) string {
		t.Helper()
		body, err := caller.send(method, params)
		if err != nil || strings.Contains(body, probe.key) {
			t.Fatalf("gateway %s failed or leaked credential", method)
		}
		return body
	}
	if !strings.Contains(viaGateway(c, "initialize", initParams()), "protocolVersion") || c.sid == "" {
		t.Fatal("gateway session initialization failed")
	}
	viaGateway(c, "notifications/initialized", empty)
	got := catalog(t, viaGateway(c, "tools/list", empty), "firecrawl_")
	if !reflect.DeepEqual(got, full) {
		t.Fatalf("tool names or input schemas differ: gateway=%d direct=%d", len(got), len(full))
	}
	unbound := &client{url: c.url, key: bob, sid: c.sid}
	body := viaGateway(unbound, "tools/list", empty)
	if !strings.Contains(body, "credential use denied") || strings.Contains(body, "inputSchema") || probe.allowed.Load() != 1 || probe.denied.Load() != 1 {
		t.Fatalf("expected unbound client denied on same session, allowed=%d denied=%d", probe.allowed.Load(), probe.denied.Load())
	}
	t.Logf("gateway matched %d tool names and input schemas, unbound key denied on same session", len(got))
	if !probe.usage {
		return
	}
	params := map[string]any{
		"name":      "firecrawl_firecrawl_credit_usage",
		"arguments": map[string]string{"view": "current"},
	}
	denied := viaGateway(unbound, "tools/call", params)
	if !strings.Contains(denied, "credential use denied") || usageOK(denied) || probe.denied.Load() != 2 || probe.allowed.Load() != 1 {
		t.Fatal("expected the unbound identity to be denied before the usage call")
	}
	if !usageOK(viaGateway(c, "tools/call", params)) || probe.allowed.Load() != 2 {
		t.Fatal("expected one successful read-only usage call after identity switch")
	}
	t.Log("usage denied for unbound identity and succeeded for original identity on the same session")
}

func TestUsageProbe(t *testing.T) {
	p := &discoveryProbe{}
	call := broker.Call{ClientURI: "spiffe://lab/gateway", Backend: "firecrawl-only", Service: "firecrawl", KeyID: "alice", Operation: "firecrawl_credit_usage"}
	check := func(want bool) {
		t.Helper()
		got, err := p.Lookup(t.Context(), call)
		if err != nil || (got.Ref != "") != want {
			t.Fatal("wrong usage authorization")
		}
	}
	check(false)
	p.usage = true
	check(true)
	call.KeyID = "bob"
	check(false)
	call.KeyID = "alice"
	call.Operation = "other"
	check(false)
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"result":{"structuredContent":{"remainingCredits":0}}}`, true},
		{`data: {"result":{"content":[{"type":"text","text":"{\"remainingCredits\":42}"}]}}`, true},
		{`{"result":{"isError":true,"structuredContent":{"remainingCredits":42}}}`, false},
		{`{"error":{"message":"remainingCredits"}}`, false},
		{`{"result":{"structuredContent":{"remainingCredits":null}}}`, false},
	} {
		if usageOK(tc.body) != tc.ok {
			t.Errorf("unexpected usage check for synthetic response %s", tc.body)
		}
	}
}
