package agentgateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/url"
	"testing"

	"cred-broker/internal/broker"
	api "github.com/agentgateway/agentgateway/api"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/types/known/structpb"
)

type auditCapture struct {
	capture
	recorded []broker.Call
	fail     bool
}

func (a *auditCapture) Record(_ context.Context, c broker.Call, _ broker.Selection, _ string) error {
	a.recorded = append(a.recorded, c)
	if a.fail {
		return errors.New("private audit diagnostic")
	}
	return nil
}

func FuzzGatewayIsolation(f *testing.F) {
	uri, _ := url.Parse("spiffe://lab/gw")
	cert := &x509.Certificate{URIs: []*url.URL{uri}}
	state := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}}
	ctx := peer.NewContext(f.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: state}})
	for _, method := range []string{"tools/list", "tools/call"} {
		body := []byte(`{"name":"echo","keyId":"forged","arguments":{"backend":"other","token":"private"}}`)
		f.Add(method, body, []byte("trace"), true, false)
		f.Add(method, body, []byte("trace\r\nprivate"), false, false)
		f.Add(method, body, []byte("trace"), true, true)
	}
	f.Fuzz(func(t *testing.T, method string, body, trace []byte, identified, auditFails bool) {
		reg := &auditCapture{fail: auditFails}
		s := Server{Broker: broker.Broker{Registry: reg, Secrets: reg}}
		key := ""
		if identified {
			key = "verified"
		}
		meta, _ := structpb.NewStruct(map[string]any{"backend": "scope", "keyId": key})
		r, err := s.CheckRequest(ctx, &api.McpRequest{
			Method: method, ServiceNames: []string{"target"}, McpRequest: body,
			MetadataContext: meta, Headers: []*api.McpHeader{{Key: "x-request-id", Value: trace}},
		})
		if err != nil || len(reg.calls) > 1 || len(reg.recorded) != len(reg.calls) {
			t.Fatal("lookup and audit disagree")
		}
		if len(reg.calls) == 1 {
			c := reg.calls[0]
			if reg.recorded[0] != c || c.ClientURI != uri.String() || c.KeyID != key || c.Backend != "scope" ||
				c.Service != "target" || !requestID.MatchString(c.RequestID) {
				t.Fatal("untrusted data changed identity, routing or audit context")
			}
			if !(method == "tools/list" && c.Discovery && c.Operation == "" ||
				method == "tools/call" && !c.Discovery && c.Operation != "") {
				t.Fatal("wrong binding type")
			}
		}
		if !identified || auditFails || len(reg.calls) == 0 {
			if r.GetError().GetReason() != "credential use denied" || r.GetHeaderMutation() != nil {
				t.Fatal("unexpected data returned on denial")
			}
			return
		}
		headers := r.GetHeaderMutation().GetSet()
		if r.GetPass() == nil || len(headers) != 1 || headers[0].Key != "authorization" || string(headers[0].Value) != "Bearer token" {
			t.Fatal("unexpected authorization mutation")
		}
	})
}
