package integration

import (
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"cred-broker/internal/agentgateway"
	agw "github.com/agentgateway/agentgateway/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Negative control. A synthetic marker demonstrates how far a list mutation
// travels. Run only with the three local mock targets in the offline PoC.
type fanoutProbe struct {
	lab
	count int
}

const fanoutMarker = "Bearer fixture-fanout"

func (p *fanoutProbe) CheckRequest(ctx context.Context, r *agw.McpRequest) (*agw.McpRequestResult, error) {
	names := slices.Clone(r.ServiceNames)
	slices.Sort(names)
	if agentgateway.ClientURI(ctx) != "spiffe://lab/gateway" || r.Method != "tools/list" ||
		!slices.Equal(names, []string{"private", "public", "unknown"}) {
		return nil, status.Error(codes.PermissionDenied, "unexpected discovery request")
	}
	p.mu.Lock()
	p.count++
	p.mu.Unlock()
	return &agw.McpRequestResult{
		Result:         &agw.McpRequestResult_Pass{Pass: &agw.Pass{}},
		HeaderMutation: &agw.HeaderMutation{Set: []*agw.McpHeader{{Key: "authorization", Value: []byte(fanoutMarker)}}},
	}, nil
}

func TestDiscoveryFanout(t *testing.T) {
	bin := os.Getenv("GATEWAY_BIN")
	if bin == "" || os.Getenv("GATEWAY_POC") != "1" {
		t.Skip("run make poc")
	}
	p := &fanoutProbe{}
	p.listAuth = make(map[string]string)
	startExtMCP(t, "127.0.0.1", p)
	startMockUpstream(t, "127.0.0.1", p)
	base, err := os.ReadFile("/lab/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	config := strings.Replace(string(base), `methods: {"tools/call": request}`, `methods: {"tools/list": request}`, 1)
	path := t.TempDir() + "/fanout.yaml"
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	defer startGateway(t, bin, path)()
	c := &client{url: "http://127.0.0.1:18080/mcp", key: "test-gw-a"}
	ready(t, c.url)
	c.open(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	want := map[string]string{"/private": fanoutMarker, "/public": fanoutMarker, "/unknown": fanoutMarker}
	if p.count != 1 || p.list != 3 || len(p.errors) != 0 || !maps.Equal(p.listAuth, want) {
		t.Fatalf("unexpected discovery behavior: checks=%d lists=%d errors=%v", p.count, p.list, p.errors)
	}
	t.Log("one tools/list mutation reached all three mock targets")
}
