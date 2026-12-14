// Package management exposes the user and gateway registrar API over HTTPS.
package management

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"cred-broker/internal/broker"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type Config struct {
	Issuer, ClientID, ClientSecret, RedirectURL string
	ToolCatalogFile                             string
}

type server struct {
	store             broker.Store
	issuer            string
	catalog           string
	localPasswordHash []byte
	verifier          *oidc.IDTokenVerifier
	oauth             oauth2.Config
}

// Only the user's browser follows authorization redirects. Discovery, token
// exchange and signing key retrieval must use the configured HTTPS endpoints.
var oidcClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

const (
	sessionName = "__Host-cred-session"
	flowName    = "__Host-cred-flow"
)

func validHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && u.Scheme == "https" && u.User == nil && u.Fragment == ""
}

func New(ctx context.Context, store broker.Store, c Config) (http.Handler, error) {
	if !validHTTPS(c.Issuer) || !validHTTPS(c.RedirectURL) {
		return nil, errors.New("OIDC requires HTTPS")
	}
	if c.ClientID == "" || c.ClientSecret == "" {
		return nil, errors.New("missing OIDC client credentials")
	}
	catalog, err := loadCatalog(c.ToolCatalogFile)
	if err != nil {
		return nil, err
	}
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, oidcClient), c.Issuer)
	if err != nil {
		return nil, err
	}
	var metadata struct {
		JWKS string `json:"jwks_uri"`
	}
	endpoint := p.Endpoint()
	if p.Claims(&metadata) != nil || !validHTTPS(metadata.JWKS) || !validHTTPS(endpoint.AuthURL) || !validHTTPS(endpoint.TokenURL) {
		return nil, errors.New("OIDC provider endpoints require HTTPS")
	}
	keyCtx := oidc.ClientContext(context.Background(), oidcClient)
	s := &server{store: store, issuer: c.Issuer, catalog: catalog, verifier: p.VerifierContext(keyCtx, &oidc.Config{ClientID: c.ClientID}), oauth: oauth2.Config{
		ClientID: c.ClientID, ClientSecret: c.ClientSecret, Endpoint: endpoint, RedirectURL: c.RedirectURL, Scopes: []string{oidc.ScopeOpenID},
	}}
	return s.routes(), nil
}

// NewLocal serves the single-user example without an OIDC provider. The
// installer supplies a random 32-byte password encoded as unpadded base64url.
func NewLocal(store broker.Store, catalogPath, password string) (http.Handler, error) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(password)
	if err != nil || len(raw) != 32 || len(password) != base64.RawURLEncoding.EncodedLen(32) {
		return nil, errors.New("invalid local login password format")
	}
	catalog, err := loadCatalog(catalogPath)
	if err != nil {
		return nil, err
	}
	if catalog == "{}" {
		catalog = `{"search":["query","fetch"]}`
	}
	s := server{store: store, issuer: broker.LocalIssuer, catalog: catalog, localPasswordHash: hash(password)}
	return s.routes(), nil
}

func (s *server) localLogin(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Cred-Broker") != "1" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	var input struct {
		Password string `json:"password"`
	}
	if !decode(r, &input) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare(hash(input.Password), s.localPasswordHash) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if s.startSession(w, r, broker.LocalIssuer, broker.LocalSubject, time.Now().Add(time.Hour)) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func cookie(w http.ResponseWriter, name, value string, ttl int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: ttl, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func hash(value string) []byte { sum := sha256.Sum256([]byte(value)); return sum[:] }
func challenge(label, verifier string) string {
	return base64.RawURLEncoding.EncodeToString(hash(label + ":" + verifier))
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	verifier := oauth2.GenerateVerifier()
	// The UI marker is part of the PKCE verifier and state, never a return URL.
	if r.URL.Query().Get("ui") == "1" {
		verifier = "ui." + verifier
	}
	cookie(w, flowName, verifier, 300)
	u := s.oauth.AuthCodeURL(challenge("state", verifier), oauth2.S256ChallengeOption(verifier), oidc.Nonce(challenge("nonce", verifier)))
	http.Redirect(w, r, u, http.StatusFound)
}

func (s *server) callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	flow, err := r.Cookie(flowName)
	cookie(w, flowName, "", -1)
	q := r.URL.Query()
	if err != nil || flow.Value == "" || q.Get("code") == "" || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(challenge("state", flow.Value))) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	token, err := s.oauth.Exchange(oidc.ClientContext(ctx, oidcClient), q.Get("code"), oauth2.VerifierOption(flow.Value))
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := s.verifier.Verify(ctx, raw)
	if err != nil || id.Subject == "" || id.Nonce != challenge("nonce", flow.Value) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	expiry := time.Now().Add(time.Hour)
	if id.Expiry.Before(expiry) {
		expiry = id.Expiry
	}
	if !s.startSession(w, r, id.Issuer, id.Subject, expiry) {
		return
	}
	if strings.HasPrefix(flow.Value, "ui.") {
		http.Redirect(w, r, "/", http.StatusSeeOther)
	} else {
		http.Redirect(w, r, "/v1/me", http.StatusSeeOther)
	}
}

func (s *server) startSession(w http.ResponseWriter, r *http.Request, issuer, subject string, expiry time.Time) bool {
	session := oauth2.GenerateVerifier()
	err := s.store.CreateSession(r.Context(), issuer, subject, hash(session), expiry)
	if errors.Is(err, broker.ErrDenied) {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return false
	}
	cookie(w, sessionName, session, 3600)
	return true
}

type endpoint func(http.ResponseWriter, *http.Request, broker.Change) error

func (s *server) authenticated(fn endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" && r.Header.Get("X-Cred-Broker") != "1" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		c, err := r.Cookie(sessionName)
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		a := broker.Change{Gateway: r.PathValue("gateway"), Key: r.PathValue("key"), Target: r.PathValue("target"), Operation: r.PathValue("operation"), Credential: r.PathValue("credential")}
		a.Actor, err = s.store.SessionUser(r.Context(), hash(c.Value), s.issuer)
		if errors.Is(err, broker.ErrDenied) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// Another tab can change the browser's session while a form is open.
		// This optional precondition can only reject, never select an actor.
		if expected := r.Header.Get("X-Cred-Broker-User"); expected != "" && expected != a.Actor {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if !validPath(a) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		err = fn(w, r, a)
		switch {
		case err == nil:
			return
		case errors.Is(err, errBadInput):
			w.WriteHeader(http.StatusBadRequest)
		case errors.Is(err, broker.ErrDenied):
			w.WriteHeader(http.StatusForbidden)
		case errors.Is(err, broker.ErrConflict):
			w.WriteHeader(http.StatusConflict)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}
}

func (s *server) logout(w http.ResponseWriter, r *http.Request, _ broker.Change) error {
	c, _ := r.Cookie(sessionName)
	if err := s.store.Logout(r.Context(), hash(c.Value)); err != nil {
		return err
	}
	cookie(w, sessionName, "", -1)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
