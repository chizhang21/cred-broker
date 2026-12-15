package integration

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Run inside the broker Pod. Never send the generated password off loopback.
func TestLocalHelm(t *testing.T) {
	phase := os.Getenv("LOCAL_PHASE")
	if phase != "seed" && phase != "restore" {
		t.Skip("run make okd-local")
	}
	if _, err := os.Stat("/var/run/secrets/kubernetes.io/serviceaccount/token"); !os.IsNotExist(err) {
		t.Fatal("broker has an API token mount")
	}
	requireUnpaired(t)
	request := localLogin(t, "/work/broker", nil)
	if phase == "seed" {
		localProvision(t, "/work/broker", nil)
		credential := localBind(t, request)
		request("POST", "/v1/credentials/"+credential+"/rotate", `{"version":1,"value":"fixture-local-2"}`, 204)
	}
	var profile struct {
		Credentials []struct {
			CredentialID string
			Version      int
		}
		Bindings []struct{ CredentialID, Operation string }
	}
	if json.Unmarshal(request("GET", "/v1/me", "", 200), &profile) != nil ||
		len(profile.Credentials) != 1 || len(profile.Bindings) != 1 || profile.Credentials[0].Version != 2 ||
		profile.Bindings[0].CredentialID != profile.Credentials[0].CredentialID || profile.Bindings[0].Operation != "echo" {
		t.Fatal("expected exactly one rotated credential and its binding")
	}
	request("POST", "/logout", "", 204)
	request("GET", "/v1/me", "", 401)
	t.Logf("%s: verified HTTPS, local login, credential version and tool binding", phase)
}

func requireUnpaired(t *testing.T) {
	t.Helper()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", "127.0.0.1:9443", &tls.Config{ServerName: "broker", MinVersion: tls.VersionTLS13})
	if err == nil {
		c.Close()
		t.Fatal("gateway served TLS before trust was configured")
	}
	if !strings.Contains(err.Error(), "remote error: tls:") {
		t.Fatalf("expected a TLS rejection from the unpaired listener: %v", err)
	}
}

type localRequest func(method, path, body string, want int) []byte

func localLogin(t *testing.T, bin string, env []string) localRequest {
	t.Helper()
	read := func(arg string) []byte {
		cmd := exec.CommandContext(t.Context(), bin, arg)
		cmd.Env = env
		b, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return bytes.TrimSpace(b)
	}
	pass := read("local-password")
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(read("local-cert")) || len(pass) != 43 {
		t.Fatal("missing login or public certificate")
	}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}}
	t.Cleanup(c.CloseIdleConnections)
	request := func(method, path, body string, want int) []byte {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, "https://127.0.0.1:8443"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("X-Cred-Broker", "1")
		r.Header.Set("Content-Type", "application/json")
		res, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want || bytes.Contains(data, pass) || bytes.Contains(data, []byte("fixture-local")) {
			t.Fatalf("unexpected response for %s %s (status %d)", method, path, res.StatusCode)
		}
		return data
	}
	request("GET", "/v1/me", "", 401)
	request("POST", "/login", `{"password":"wrong"}`, 401)
	request("POST", "/login", `{"password":"`+string(pass)+`"}`, 204)
	return request
}

func localProvision(t *testing.T, bin string, env []string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, "provision")
	cmd.Env = env
	cmd.Stdin = strings.NewReader(`{"gatewayId":"lab","keyId":"alice","clientURI":"spiffe://lab/gateway","targetId":"search","backend":"lab","service":"private","mode":"Personal"}`)
	if err := cmd.Run(); err != nil {
		t.Fatal("local key registration failed", err)
	}
}

const localBinding = "/v1/bindings/lab/alice/search/echo"

func localBind(t *testing.T, request localRequest) string {
	t.Helper()
	var created struct{ CredentialID string }
	data := request("POST", "/v1/credentials", `{"targetId":"search","name":"work","value":"fixture-local"}`, 201)
	if json.Unmarshal(data, &created) != nil || created.CredentialID == "" {
		t.Fatal("missing credential")
	}
	request("PUT", localBinding, `{"credentialId":"`+created.CredentialID+`"}`, 204)
	return created.CredentialID
}

// Exercise both local login backends against the actual gateway binary,
// with no identity provider and no preinstalled gateway trust.
func TestLocalGateway(t *testing.T) {
	if os.Getenv("STORAGE_MATRIX") != "1" || os.Getenv("GATEWAY_BIN") == "" {
		t.Skip("run make standalone or make integration")
	}
	t.Run("sqlite-file", func(t *testing.T) { testLocalGateway(t, "file") })
	t.Run("sqlite-openbao", func(t *testing.T) { testLocalGateway(t, "openbao") })
}

func testLocalGateway(t *testing.T, backend string) {
	dir := t.TempDir()
	bin := os.Getenv("BROKER_BIN")
	cmd := exec.CommandContext(t.Context(), bin)
	cmd.Env = append(os.Environ(), "CRED_BROKER_MODE=local", "METADATA_BACKEND=sqlite",
		"SECRETS_BACKEND="+backend, "DATA_DIR="+dir, "TLS_CERT="+dir+"/server.crt",
		"TLS_KEY="+dir+"/server.key", "GATEWAY_CA="+dir+"/ca.crt")
	if backend == "file" {
		cmd.Env = append(cmd.Env, "MASTER_KEY_FILE=/run/cred-broker/master")
	} else {
		if err := os.WriteFile(dir+"/token", []byte(limitedToken(t)), 0600); err != nil {
			t.Fatal(err)
		}
		cmd.Env = append(cmd.Env, "BAO_KV_URL="+baoURL+"secret", "BAO_TOKEN_FILE="+dir+"/token")
	}
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Signal(os.Interrupt)
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
		if strings.Contains(log.String(), "fixture-local") || strings.Contains(log.String(), "test-gw-") {
			t.Error("credential logged")
		}
	}()
	for range 100 {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:8443", time.Second)
		if err == nil {
			conn.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	request := localLogin(t, bin, cmd.Env)
	requireUnpaired(t)
	for _, name := range []string{"server.crt", "server.key", "ca.crt"} {
		data, err := os.ReadFile("/lab/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/"+name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	requireClientCertificate(t, "127.0.0.1:9443")
	upstream := &lab{calls: map[string][]string{}}
	startMockUpstream(t, "127.0.0.1", upstream)
	defer startGateway(t, os.Getenv("GATEWAY_BIN"), "/lab/gateway.yaml")()
	caller := &client{url: "http://127.0.0.1:18080/mcp", key: "test-gw-a"}
	ready(t, caller.url)
	caller.open(t)
	check := checkUpstream(t, upstream, caller)
	check("echo", "")
	localProvision(t, bin, cmd.Env)
	check("echo", "")
	credential := localBind(t, request)
	check("echo", "Bearer fixture-local")
	caller.key = "test-gw-b"
	check("echo", "")
	caller.key = "test-gw-a"
	request("POST", "/v1/credentials/"+credential+"/rotate", `{"version":1,"value":"fixture-local-2"}`, 204)
	check("echo", "Bearer fixture-local-2")
	request("DELETE", localBinding, "", 204)
	check("echo", "")
	request("PUT", localBinding, `{"credentialId":"`+credential+`"}`, 204)
	check("echo", "Bearer fixture-local-2")
	revoke := exec.CommandContext(t.Context(), bin, "revoke", "lab", "alice")
	revoke.Env = cmd.Env
	if err := revoke.Run(); err != nil {
		t.Fatal(err)
	}
	check("echo", "")
	t.Log("local login, late mTLS pairing, key isolation, rotation, unbind and key revocation passed")
}
