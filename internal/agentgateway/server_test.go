package agentgateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/url"
	"strings"
	"testing"

	"cred-broker/internal/broker"
	api "github.com/agentgateway/agentgateway/api"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/types/known/structpb"
)

type capture struct {
	broker.SecretStore
	calls []broker.Call
}

func (c *capture) Lookup(_ context.Context, call broker.Call) (broker.Selection, error) {
	c.calls = append(c.calls, call)
	return broker.Selection{Mode: "Personal", OwnerID: "owner", GatewayID: "g", TargetID: "t", Ref: "ref", CredentialID: "id", DiscoveryEnabled: true}, nil
}
func (c *capture) Read(context.Context, string) (string, error)                        { return "token", nil }
func (c *capture) Record(context.Context, broker.Call, broker.Selection, string) error { return nil }

func TestTrustedContext(t *testing.T) {
	f := &capture{}
	s := Server{Broker: broker.Broker{Registry: f, Secrets: f}}
	uri, _ := url.Parse("spiffe://lab/gw")
	cert := &x509.Certificate{URIs: []*url.URL{uri}}
	tlsPeer := func(state tls.ConnectionState) context.Context {
		return peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: state}})
	}
	ctx := tlsPeer(tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}})
	meta, _ := structpb.NewStruct(map[string]any{"backend": "scope", "keyId": "verified", "gatewayId": "wrong"})
	req := &api.McpRequest{Method: "tools/call", ServiceNames: []string{"target"}, McpRequest: []byte(`{"name":"echo","arguments":{"keyId":"wrong"}}`), MetadataContext: meta, Headers: []*api.McpHeader{{Key: "x-request-id", Value: []byte("trace")}}}
	want := broker.Call{ClientURI: uri.String(), Backend: "scope", KeyID: "verified", Service: "target", Operation: "echo", RequestID: "trace"}
	r, err := s.CheckRequest(ctx, req)
	if err != nil || r.GetPass() == nil || len(r.HeaderMutation.GetSet()) != 1 || len(f.calls) != 1 || f.calls[0] != want {
		t.Fatal("wrong mapping")
	}
	h := r.HeaderMutation.Set[0]
	if h.Key != "authorization" || string(h.Value) != "Bearer token" {
		t.Fatal("wrong header")
	}
	deny := func(ctx context.Context) {
		t.Helper()
		r, err := s.CheckRequest(ctx, req)
		if err != nil || r.GetError() == nil || r.HeaderMutation != nil || len(f.calls) != 1 {
			t.Fatal("malformed input reached lookup")
		}
	}
	deny(t.Context())
	// Only a verified leaf with exactly one URI can identify a gateway.
	deny(tlsPeer(tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}))
	other, _ := url.Parse("spiffe://lab/other")
	for _, leaf := range []*x509.Certificate{{}, {URIs: []*url.URL{uri, other}}} {
		deny(tlsPeer(tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf, cert}}}))
	}
	for _, bad := range []string{strings.Repeat("x", 257), "bad\x00id", "bad\nkey"} {
		meta.Fields["keyId"] = structpb.NewStringValue(bad)
		deny(ctx)
	}
	meta.Fields["keyId"] = structpb.NewStringValue("verified")
	req.Headers[0].Key = "X-Key-ID"
	deny(ctx)
	req.Headers = nil
	req.ServiceNames = []string{"a", "b"}
	deny(ctx)
	req.Method = "tools/list"
	deny(ctx)
	req.ServiceNames = nil
	deny(ctx)
	req.ServiceNames = []string{"target"}
	req.Method = "initialize"
	deny(ctx)
	req.Method = "tools/call"
	req.McpRequest = []byte(`{"Name":"wrong"}`)
	deny(ctx)
	req.Method = "tools/list"
	req.Headers = []*api.McpHeader{{Key: "x-request-id", Value: []byte("trace")}}
	want.Operation, want.Discovery = "", true
	for i, body := range [][]byte{nil, []byte(`{"name":"echo","keyId":"other","cursor":"next"}`)} {
		req.McpRequest = body
		r, err := s.CheckRequest(ctx, req)
		if err != nil || r.GetPass() == nil || len(r.HeaderMutation.GetSet()) != 1 || len(f.calls) != i+2 || f.calls[i+1] != want {
			t.Fatal("discovery did not use the trusted context on every page")
		}
	}
}
