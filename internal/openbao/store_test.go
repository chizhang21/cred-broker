package openbao

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestTokenSource(t *testing.T) {
	const address = "https://bao.example/v1/secret"
	file := t.TempDir() + "/token"
	if _, err := NewWithToken(address, "a", file); err == nil {
		t.Fatal("ambiguous token source")
	}
	if _, err := New(address, " "); err == nil {
		t.Fatal("missing token accepted")
	}
	if _, err := New("http://bao.example/v1/secret", "test"); err == nil {
		t.Fatal("non-local plaintext accepted")
	}
	s, err := NewWithToken(address, "", file)
	if err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{"", " \n"} {
		if payload != "" {
			if err := os.WriteFile(file, []byte(payload), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Ready(t.Context()); err == nil {
			t.Fatal("unusable token file accepted")
		}
	}
}

func TestMetadataReadiness(t *testing.T) {
	for _, tc := range []struct {
		code    int
		payload string
		ready   bool
	}{
		{404, `{"errors":[]}`, true},
		{404, `{"errors":["no mount"]}`, false},
		{404, `{}`, false},
		{403, `{"errors":[]}`, false},
		{503, "", false},
		{200, `{}`, false},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/v1/secret/metadata/cred-broker/00000000-0000-0000-0000-000000000000" || r.Header.Get("X-Vault-Token") != "lab" {
					t.Error("unexpected readiness request")
				}
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.payload)
			}))
			defer srv.Close()
			s, err := New(srv.URL+"/v1/secret", "lab")
			if err != nil {
				t.Fatal(err)
			}
			if (s.Ready(t.Context()) == nil) != tc.ready {
				t.Error("unexpected readiness")
			}
		})
	}
}
