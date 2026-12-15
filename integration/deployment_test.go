package integration

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	api "github.com/agentgateway/agentgateway/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestDeployedBroker(t *testing.T) {
	switch os.Getenv("DEPLOYMENT_PHASE") {
	case "before":
		waitOIDCStatus(t, oidcBroker+"/livez", 204)
		waitOIDCStatus(t, oidcBroker+"/readyz", 503)
		t.Log("invalid service token: live 204, ready 503")
		return
	case "after":
		waitOIDCStatus(t, "https://cred-broker-management:8443/readyz", 204)
		waitOIDCStatus(t, "https://cred-broker-management:8443/", 200)
		waitOIDCStatus(t, "https://cred-broker-management:8443/app.js", 200)
	case "runtime":
		checkDeployedRuntime(t)
		return
	default:
		t.Skip("run make okd-deployment")
	}
	c := dexLogin(t, "https://127.0.0.2:5556/dex", "")
	oidcMe(t, c, 200)
	const data = `{"targetId":"t","name":"work","value":"fixture-deployment"}`
	req, err := http.NewRequest("POST", oidcBroker+"/v1/credentials", strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Cred-Broker", "1")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 201 || strings.Contains(string(body), "fixture-") {
		t.Fatalf("invalid credential creation response, status=%d", resp.StatusCode)
	}
	t.Log("Service TLS, readiness, Dex login and personal credential write passed")
}

func checkDeployedRuntime(t *testing.T) {
	pair, err := tls.LoadX509KeyPair("/work/client.crt", "/work/client.key")
	if err != nil {
		t.Fatal(err)
	}
	meta, _ := structpb.NewStruct(map[string]any{"backend": "lab", "keyId": "alice"})
	req := &api.McpRequest{Method: "tools/call", ServiceNames: []string{"private"},
		McpRequest: []byte(`{"name":"echo"}`), MetadataContext: meta}
	const address = "cred-broker:9443"
	requireClientCertificate(t, address)
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}}
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res, err := api.NewExtMcpClient(conn).CheckRequest(ctx, req)
	h := res.GetHeaderMutation().GetSet()
	if err != nil || res.GetPass() == nil || len(h) != 1 || h[0].Key != "authorization" || string(h[0].Value) != "Bearer fixture-deployment" {
		t.Fatalf("runtime check failed: %v", err)
	}
	t.Log("mTLS Service rejected missing client certificate and authorized the registered gateway")
}

func requireClientCertificate(t *testing.T, address string) {
	t.Helper()
	// In TLS 1.3 the client may finish its handshake before the server
	// rejects the missing certificate. Read the TLS alert before writing any
	// HTTP/2 frames, otherwise gRPC may report only a racing broken pipe.
	dialer := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{"h2"}}}
	for range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		socket, err := dialer.DialContext(ctx, "tcp", address)
		cancel()
		if err == nil {
			socket.SetReadDeadline(time.Now().Add(3 * time.Second))
			var buf [1]byte
			_, err = socket.Read(buf[:])
			socket.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "certificate required") {
			t.Fatalf("expected explicit missing certificate alert: %v", err)
		}
	}
}
