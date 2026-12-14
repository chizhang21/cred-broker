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
	if c, err := net.DialTimeout("tcp", "127.0.0.1:9443", time.Second); err == nil {
		c.Close()
		t.Fatal("unexpected gateway listener")
	}
	read := func(arg string) []byte {
		b, err := exec.CommandContext(t.Context(), "/work/broker", arg).Output()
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
	defer c.CloseIdleConnections()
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
	if phase == "seed" {
		var created struct{ CredentialID string }
		data := request("POST", "/v1/credentials", `{"targetId":"search","name":"work","value":"fixture-local"}`, 201)
		if json.Unmarshal(data, &created) != nil || created.CredentialID == "" {
			t.Fatal("missing credential")
		}
		request("PUT", "/v1/bindings/local/local/search/query", `{"credentialId":"`+created.CredentialID+`"}`, 204)
		request("POST", "/v1/credentials/"+created.CredentialID+"/rotate", `{"version":1,"value":"fixture-local-2"}`, 204)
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
		profile.Bindings[0].CredentialID != profile.Credentials[0].CredentialID || profile.Bindings[0].Operation != "query" {
		t.Fatal("expected exactly one rotated credential and its binding")
	}
	request("POST", "/logout", "", 204)
	request("GET", "/v1/me", "", 401)
	t.Logf("%s: verified HTTPS, local login, credential version and tool binding", phase)
}
