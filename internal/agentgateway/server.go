// Package agentgateway is the only production package that knows the ExtMCP protocol.
package agentgateway

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"cred-broker/internal/broker"
	api "github.com/agentgateway/agentgateway/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

type Server struct {
	api.UnimplementedExtMcpServer
	Broker broker.Broker
}

func Register(server grpc.ServiceRegistrar, b broker.Broker) {
	api.RegisterExtMcpServer(server, &Server{Broker: b})
}

func ClientURI(ctx context.Context) string {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return ""
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 {
		return ""
	}
	cert := info.State.VerifiedChains[0][0]
	if len(cert.URIs) != 1 {
		return ""
	}
	return cert.URIs[0].String()
}

var requestID = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,96}$`)

func (s *Server) CheckRequest(ctx context.Context, req *api.McpRequest) (*api.McpRequestResult, error) {
	deny := &api.McpRequestResult{Result: &api.McpRequestResult_Error{Error: &api.AuthorizationError{Code: api.AuthorizationError_PERMISSION_DENIED, Reason: "credential use denied"}}}
	if len(req.ServiceNames) != 1 {
		return deny, nil
	}
	meta := req.MetadataContext.GetFields()
	c := broker.Call{ClientURI: ClientURI(ctx), Backend: meta["backend"].GetStringValue(), KeyID: meta["keyId"].GetStringValue(), Service: req.ServiceNames[0], RequestID: broker.ID()}
	if !broker.ValidField(c.KeyID) {
		return deny, nil
	}
	switch req.Method {
	case "tools/call":
		var params map[string]json.RawMessage
		if json.Unmarshal(req.McpRequest, &params) != nil || json.Unmarshal(params["name"], &c.Operation) != nil || !broker.ValidField(c.Operation) {
			return deny, nil
		}
	case "tools/list":
		// Fanout requests have no single tool body. Never derive a binding
		// from a cursor, client metadata or a synthetic tool name.
		c.Discovery = true
	default:
		return deny, nil
	}
	if len(req.Headers) > 1 {
		return deny, nil
	}
	for _, h := range req.Headers {
		if !strings.EqualFold(h.Key, "x-request-id") {
			return deny, nil
		}
		if requestID.Match(h.Value) {
			c.RequestID = string(h.Value)
		}
	}
	d, err := s.Broker.Check(ctx, c)
	if err != nil {
		return deny, nil
	}
	result := &api.McpRequestResult{Result: &api.McpRequestResult_Pass{Pass: &api.Pass{}}}
	if d.Bearer != "" {
		result.HeaderMutation = &api.HeaderMutation{Set: []*api.McpHeader{{Key: "authorization", Value: []byte("Bearer " + d.Bearer)}}}
	}
	return result, nil
}
