package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// No DNS or live cluster. Verify the API request before supplying each reply.
type masterAPI func(*http.Request) *http.Response

func (api masterAPI) RoundTrip(req *http.Request) (*http.Response, error) { return api(req), nil }

func masterReply(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

const emptySecret = `{"metadata":{"name":"test-local-master","namespace":"lab","resourceVersion":"17"},"type":"Opaque"}`

func populatedSecret(t *testing.T, key []byte) string {
	t.Helper()
	data, err := json.Marshal(map[string][]byte{"master": key})
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(emptySecret, "}") + `,"immutable":true,"data":` + string(data) + "}"
}

func masterFixture(t *testing.T) (sa, data, keys string) {
	t.Helper()
	t.Setenv("MASTER_SECRET_NAME", "test-local-master")
	sa, data, keys = t.TempDir(), t.TempDir(), t.TempDir()
	for name, value := range map[string]string{"namespace": "lab\n", "token": "synthetic-token\n"} {
		if err := os.WriteFile(filepath.Join(sa, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return
}

func TestInitMaster(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		sa, data, keys := masterFixture(t)
		var stored []byte
		patches := 0
		api := masterAPI(func(req *http.Request) *http.Response {
			deadline, ok := req.Context().Deadline()
			if !ok || time.Until(deadline) > 15*time.Second ||
				req.URL.String() != "https://kubernetes.default.svc/api/v1/namespaces/lab/secrets/test-local-master" ||
				req.Header.Get("Authorization") != "Bearer synthetic-token" {
				t.Fatal("unexpected request scope")
			}
			if req.Method == "GET" {
				if stored == nil {
					return masterReply(200, emptySecret)
				}
				return masterReply(200, populatedSecret(t, stored))
			}
			patches++
			var patch masterSecret
			if req.Method != "PATCH" || req.Header.Get("Content-Type") != "application/merge-patch+json" ||
				json.NewDecoder(req.Body).Decode(&patch) != nil || patch.Metadata.ResourceVersion != "17" ||
				!patch.Immutable || len(patch.Data) != 1 || len(patch.Data["master"]) != 32 ||
				bytes.Equal(patch.Data["master"], make([]byte, 32)) {
				t.Fatal("invalid initialization patch")
			}
			stored = patch.Data["master"]
			if conflict {
				stored = bytes.Repeat([]byte{42}, 32)
				return masterReply(http.StatusConflict, "")
			}
			return masterReply(200, populatedSecret(t, stored))
		})
		for i := range 2 {
			if i == 1 {
				if err := os.Mkdir(filepath.Join(data, "metadata"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := prepareMaster(t.Context(), api, sa, data, keys); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(keys, "master")
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, stored) || patches != 1 {
				t.Fatal("did not keep the authoritative key on retry")
			}
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("master is not private")
			}
		}
	}
}

func TestInitMasterRefusesUnsafeState(t *testing.T) {
	for _, tc := range []struct {
		name, existing, body string
		status               int
	}{
		{"prior metadata", "metadata", emptySecret, 200},
		{"prior ciphertext", "secrets", emptySecret, 200},
		{"missing secret", "", "synthetic-token", 404},
		{"wrong length", "", populatedSecret(t, []byte("too-short")), 200},
		{"mutable secret", "", strings.Replace(populatedSecret(t, make([]byte, 32)), "true", "false", 1), 200},
		{"wrong identity", "", strings.Replace(emptySecret, "lab", "other", 1), 200},
		{"malformed", "", emptySecret + "synthetic-token", 200},
		{"oversized", "", emptySecret + strings.Repeat(" ", 64<<10), 200},
		{"redirect", "", "", 307},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sa, data, keys := masterFixture(t)
			if tc.existing != "" {
				if err := os.Symlink("missing", filepath.Join(data, tc.existing)); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			api := masterAPI(func(req *http.Request) *http.Response {
				calls++
				resp := masterReply(tc.status, tc.body)
				resp.Header.Set("Location", "https://other.invalid/")
				return resp
			})
			err := prepareMaster(t.Context(), api, sa, data, keys)
			if err == nil || strings.Contains(err.Error(), "synthetic-token") || calls != 1 {
				t.Fatal("unsafe retry, information leak or unexpected success")
			}
			if _, err := os.Stat(filepath.Join(keys, "master")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("wrote a key on failure")
			}
		})
	}
}

func TestInitMasterUnconfirmedWrite(t *testing.T) {
	for _, code := range []int{200, 403, 409} {
		sa, data, keys := masterFixture(t)
		calls := 0
		api := masterAPI(func(req *http.Request) *http.Response {
			calls++
			if req.Method == "GET" {
				return masterReply(200, emptySecret)
			}
			// Simulate a mutated response, denied update or metadata-only conflict.
			return masterReply(code, populatedSecret(t, bytes.Repeat([]byte{42}, 32)))
		})
		if err := prepareMaster(t.Context(), api, sa, data, keys); err == nil || calls > 3 {
			t.Fatalf("unexpected success or excessive retries after PATCH status %d", code)
		}
		if entries, err := os.ReadDir(keys); err != nil || len(entries) != 0 {
			t.Fatal("unconfirmed key published")
		}
	}
}
