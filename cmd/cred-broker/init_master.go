package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Only the standalone init container has these projected credentials. Never
// use the environment's proxy, API endpoint or trust roots for this request.
func initMaster(ctx context.Context) error {
	const sa = "/var/run/secrets/kubernetes.io/serviceaccount/"
	ca, err := os.ReadFile(sa + "ca.crt")
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return errors.New("missing or invalid Kubernetes API CA")
	}
	transport := &http.Transport{
		TLSClientConfig:        &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		MaxResponseHeaderBytes: 16 << 10,
	}
	defer transport.CloseIdleConnections()
	return prepareMaster(ctx, transport, sa, "/data", "/keys")
}

// Never replace the only key that can unlock an existing data volume.
func checkFreshData(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, sub := range []string{"metadata", "secrets"} {
		if _, err := root.Lstat(sub); !errors.Is(err, os.ErrNotExist) {
			return errors.New("existing storage requires the original master key")
		}
	}
	return nil
}

var masterLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

type masterSecret struct {
	Metadata  struct{ Name, Namespace, ResourceVersion string }
	Type      string
	Immutable bool
	Data      map[string][]byte
}

func prepareMaster(ctx context.Context, transport http.RoundTripper, sa, data, keys string) error {
	name := os.Getenv("MASTER_SECRET_NAME")
	namespace, err := os.ReadFile(filepath.Join(sa, "namespace"))
	ns := strings.TrimSpace(string(namespace))
	if err != nil || len(ns) > 63 || !masterLabel.MatchString(ns) || len(name) > 253 || !masterLabel.MatchString(name) {
		return errors.New("invalid master Secret name or namespace")
	}
	token, err := os.ReadFile(filepath.Join(sa, "token"))
	if err != nil || len(token) > 8192 || len(bytes.TrimSpace(token)) == 0 {
		return errors.New("invalid projected service account token")
	}
	endpoint := "https://kubernetes.default.svc/api/v1/namespaces/" + ns + "/secrets/" + name
	client := http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// Only an optimistic concurrency conflict warrants a re-read. Never
	// return request or response details containing keys or tokens.
	request := func(patch []byte) (*masterSecret, error) {
		method := http.MethodGet
		if patch != nil {
			method = http.MethodPatch
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(patch))
		if err != nil {
			return nil, err
		}
		if patch != nil {
			req.Header.Set("Content-Type", "application/merge-patch+json")
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		resp, err := client.Do(req)
		if err != nil {
			return nil, errors.New("cannot access master Secret")
		}
		defer resp.Body.Close()
		if patch != nil && resp.StatusCode == http.StatusConflict {
			return nil, nil
		}
		const max = 64 << 10
		body, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
		var s masterSecret
		if resp.StatusCode != http.StatusOK || err != nil || len(body) > max || json.Unmarshal(body, &s) != nil ||
			s.Type != "Opaque" || s.Metadata.Name != name || s.Metadata.Namespace != ns ||
			s.Metadata.ResourceVersion == "" || len(s.Metadata.ResourceVersion) > 128 {
			return nil, errors.New("invalid master Secret response")
		}
		return &s, nil
	}
	s, err := request(nil)
	if err != nil {
		return err
	}
	if len(s.Data) == 0 && !s.Immutable {
		if err = checkFreshData(data); err != nil {
			return err
		}
		master := make([]byte, 32)
		rand.Read(master)
		defer clear(master)
		patch, err := json.Marshal(map[string]any{
			"metadata":  map[string]string{"resourceVersion": s.Metadata.ResourceVersion},
			"immutable": true, "data": map[string][]byte{"master": master},
		})
		if err != nil {
			return err
		}
		s, err = request(patch)
		if err != nil {
			return err
		}
		if s == nil {
			s, err = request(nil)
			if err != nil {
				return err
			}
		} else if !bytes.Equal(s.Data["master"], master) {
			return errors.New("master Secret update was not confirmed")
		}
	}
	key := s.Data["master"]
	defer clear(key)
	if !s.Immutable || len(s.Data) != 1 || len(key) != 32 {
		return errors.New("expected immutable master Secret with exactly 32 raw bytes")
	}
	// Publish only a complete, owner-readable file in the private memory volume.
	f, err := os.CreateTemp(keys, ".master-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(key)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return errors.New("cannot stage master key")
	}
	return os.Rename(f.Name(), filepath.Join(keys, "master"))
}
