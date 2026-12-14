// Package openbao stores one immutable KV v2 version at each broker-generated path.
package openbao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"cred-broker/internal/broker"
)

type Store struct {
	address, token, tokenFile string
	client                    *http.Client
}

var unavailable = errors.New("secret store unavailable")
var validRef = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func New(address, token string) (*Store, error) {
	return NewWithToken(address, token, "")
}

// NewWithToken accepts exactly one source. Reading the file on every request
// follows atomic Secret volume updates and never falls back to a stale token.
func NewWithToken(address, token, tokenFile string) (*Store, error) {
	u, err := url.Parse(address)
	token = strings.TrimSpace(token)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (token == "") == (tokenFile == "") ||
		(u.Scheme != "https" && !(u.Scheme == "http" && u.Hostname() == "127.0.0.1")) {
		return nil, errors.New("invalid OpenBao configuration")
	}
	return &Store{address: strings.TrimRight(address, "/"), token: token, tokenFile: tokenFile, client: &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (s *Store) do(ctx context.Context, method, kind, ref string, body, out any) error {
	if !validRef.MatchString(ref) {
		return unavailable
	}
	path := s.address + "/" + kind + "/cred-broker/" + ref
	if method == "GET" && kind == "data" {
		path += "?version=1"
	}
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return unavailable
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, path, &buf)
	if err != nil {
		return unavailable
	}
	token := s.token
	if s.tokenFile != "" {
		raw, err := os.ReadFile(s.tokenFile)
		if err != nil {
			return unavailable
		}
		token = strings.TrimSpace(string(raw))
		if token == "" {
			return unavailable
		}
	}
	req.Header.Set("X-Vault-Token", token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return unavailable
	}
	defer resp.Body.Close()
	if kind == "metadata" && resp.StatusCode == http.StatusNotFound {
		var missing struct {
			Errors []string `json:"errors"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&missing) == nil && missing.Errors != nil && len(missing.Errors) == 0 {
			return broker.ErrAbsent
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return unavailable
	}
	if out != nil && json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(out) != nil {
		return unavailable
	}
	return nil
}

// Ready exercises the existing metadata ACL without fetching a Tool Key.
// The nil UUID is outside the generated v4 reference space. A KV v2 missing
// key response is expected, an arbitrary HTTP 404 is not sufficient.
func (s *Store) Ready(ctx context.Context) error {
	err := s.do(ctx, http.MethodGet, "metadata", "00000000-0000-0000-0000-000000000000", nil, nil)
	if errors.Is(err, broker.ErrAbsent) {
		return nil
	}
	return unavailable
}

func (s *Store) Write(ctx context.Context, ref, value string) error {
	var r struct{ Data struct{ Version int } }
	err := s.do(ctx, "POST", "data", ref, map[string]any{"options": map[string]int{"cas": 0}, "data": map[string]string{"value": value}}, &r)
	if err != nil || r.Data.Version != 1 {
		return unavailable
	}
	return nil
}

func (s *Store) Read(ctx context.Context, ref string) (string, error) {
	var r struct {
		Data struct {
			Data     struct{ Value string }
			Metadata struct {
				Version   int
				Destroyed bool
			}
		}
	}
	err := s.do(ctx, "GET", "data", ref, nil, &r)
	if err != nil || r.Data.Metadata.Version != 1 || r.Data.Metadata.Destroyed || r.Data.Data.Value == "" {
		return "", unavailable
	}
	return r.Data.Data.Value, nil
}

func (s *Store) Destroy(ctx context.Context, ref string) error {
	if err := s.do(ctx, "PUT", "destroy", ref, map[string][]int{"versions": {1}}, nil); err != nil {
		return err
	}
	var r struct {
		Data struct {
			Versions map[string]struct{ Destroyed bool }
		}
	}
	if err := s.do(ctx, "GET", "metadata", ref, nil, &r); err != nil {
		return err
	}
	if !r.Data.Versions["1"].Destroyed {
		return unavailable
	}
	return nil
}
