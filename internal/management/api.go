package management

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"cred-broker/internal/broker"
)

var (
	errBadInput = errors.New("bad input")
	uuid        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func validPath(a broker.Change) bool {
	for _, v := range []string{a.Gateway, a.Key, a.Target, a.Operation} {
		if !broker.ValidField(v) {
			return false
		}
	}
	return a.Credential == "" || uuid.MatchString(a.Credential)
}

func validOperation(name string) bool {
	return strings.TrimSpace(name) != "" && validPath(broker.Change{Operation: name})
}

func validOperations(names []string) bool {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] || !validOperation(name) {
			return false
		}
		seen[name] = true
	}
	return true
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	local := s.localPasswordHash != nil
	mountUI(mux, local)
	if local {
		mux.HandleFunc("POST /login", s.localLogin)
	} else {
		mux.HandleFunc("GET /login", s.login)
		mux.HandleFunc("GET /callback", s.callback)
	}
	mux.HandleFunc("POST /logout", s.authenticated(s.logout))
	mux.HandleFunc("GET /v1/me", s.authenticated(s.me))
	mux.HandleFunc("POST /v1/credentials", s.authenticated(s.create))
	mux.HandleFunc("POST /v1/credentials/{credential}/rotate", s.authenticated(s.rotate))
	mux.HandleFunc("POST /v1/credentials/{credential}/disable", s.authenticated(s.disable))
	mux.HandleFunc("DELETE /v1/credentials/{credential}", s.authenticated(s.disable))
	for _, method := range []string{"PUT ", "DELETE "} {
		mux.HandleFunc(method+"/v1/gateways/{gateway}/keys/{key}", s.authenticated(s.register))
		mux.HandleFunc(method+"/v1/bindings/{gateway}/{key}/{target}", s.authenticated(s.bindOperations))
		mux.HandleFunc(method+"/v1/bindings/{gateway}/{key}/{target}/{operation}", s.authenticated(binding(s.store.Bind)))
		mux.HandleFunc(method+"/v1/discovery-bindings/{gateway}/{key}/{target}", s.authenticated(binding(s.store.BindDiscovery)))
	}
	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		protected.ServeHTTP(w, r.WithContext(ctx))
	})
}

func decode(r *http.Request, v any) bool {
	return decodeLimited(r, v, 16<<10)
}

func decodeLimited(r *http.Request, v any, limit int64) bool {
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, limit))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

func (s *server) me(w http.ResponseWriter, r *http.Request, a broker.Change) error {
	data, err := s.store.Profile(r.Context(), a.Actor, s.catalog)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
	return nil
}

func (s *server) register(w http.ResponseWriter, r *http.Request, a broker.Change) error {
	remove := r.Method == "DELETE"
	var input struct {
		Owner string `json:"ownerId"`
	}
	if !remove && (!decode(r, &input) || !uuid.MatchString(input.Owner)) {
		return errBadInput
	}
	if err := s.store.Register(r.Context(), a, input.Owner, remove); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func binding(write func(context.Context, broker.Change, bool) error) endpoint {
	return func(w http.ResponseWriter, r *http.Request, a broker.Change) error {
		remove := r.Method == "DELETE"
		var input struct {
			ID string `json:"credentialId"`
		}
		if !remove && ((a.Operation != "" && !validOperation(a.Operation)) || !decode(r, &input) || !uuid.MatchString(input.ID)) {
			return errBadInput
		}
		a.Credential = input.ID
		if err := write(r.Context(), a, remove); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
}

func (s *server) bindOperations(w http.ResponseWriter, r *http.Request, a broker.Change) error {
	remove := r.Method == http.MethodDelete
	type selection struct {
		Operations []string `json:"operations"`
	}
	var input struct {
		selection
		ID string `json:"credentialId"`
	}
	// 100 names of up to 256 bytes can exceed the usual 16 KiB limit.
	const limit = 32 << 10
	if remove {
		if !decodeLimited(r, &input.selection, limit) {
			return errBadInput
		}
	} else if !decodeLimited(r, &input, limit) || !uuid.MatchString(input.ID) {
		return errBadInput
	}
	if len(input.Operations) == 0 || len(input.Operations) > 100 || !validOperations(input.Operations) {
		return errBadInput
	}
	a.Credential = input.ID
	if err := s.store.BindOperations(r.Context(), a, input.Operations, remove); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *server) create(w http.ResponseWriter, r *http.Request, a broker.Change) error {
	var input struct {
		Target string `json:"targetId"`
		Name   string `json:"name"`
		Value  string `json:"value"`
	}
	if !decode(r, &input) || strings.TrimSpace(input.Name) == "" || len(input.Name) > 128 ||
		strings.ContainsRune(input.Name, 0) || input.Target == "" || !validPath(broker.Change{Target: input.Target}) || !broker.ValidToken(input.Value) {
		return errBadInput
	}
	a.Target = input.Target
	id, err := s.store.Put(r.Context(), a, input.Name, input.Value, 0)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	return json.NewEncoder(w).Encode(map[string]any{"credentialId": id, "version": 1})
}

func (s *server) rotate(w http.ResponseWriter, r *http.Request, a broker.Change) error {
	var input struct {
		Version int64  `json:"version"`
		Value   string `json:"value"`
	}
	if !decode(r, &input) || input.Version < 1 || !broker.ValidToken(input.Value) {
		return errBadInput
	}
	if _, err := s.store.Put(r.Context(), a, "", input.Value, input.Version); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *server) disable(w http.ResponseWriter, r *http.Request, a broker.Change) error {
	remove := r.Method == "DELETE"
	if err := s.store.Disable(r.Context(), a, remove); err != nil {
		return err
	}
	if remove {
		w.WriteHeader(http.StatusAccepted)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
	return nil
}
