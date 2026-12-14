package broker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
)

var ErrAbsent = errors.New("secret path absent")

type SecretStore interface {
	Write(ctx context.Context, ref, value string) error
	Read(ctx context.Context, ref string) (string, error)
	Destroy(ctx context.Context, ref string) error
}

type Call struct {
	ClientURI, Backend, Service, Operation, KeyID, RequestID string
	Discovery                                                bool // A discovery request never carries a tool operation.
}

type Selection struct {
	GatewayID, TargetID, Mode, OwnerID, CredentialID, Ref string
	DiscoveryEnabled                                      bool
}

type Registry interface {
	Lookup(context.Context, Call) (Selection, error)
	Record(context.Context, Call, Selection, string) error
}

type Broker struct {
	Registry Registry
	Secrets  SecretStore
}

// A successful empty decision is reserved for explicitly registered None targets.
type Decision struct{ Bearer string }

var ErrDenied = errors.New("credential use denied")
var token = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)

// ValidField bounds identifiers accepted by the API and gateway. Empty
// values are permitted here because individual operations check required fields.
func ValidField(s string) bool { return len(s) <= 256 && !strings.ContainsAny(s, "\x00\r\n") }

func ValidToken(v string) bool { return len(v) <= 4096 && token.MatchString(v) }
func ID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

const checkTimeout = 2 * time.Second

func (b Broker) Check(ctx context.Context, c Call) (Decision, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	if c.ClientURI == "" || c.Service == "" || c.Backend == "" || c.Discovery != (c.Operation == "") {
		return Decision{}, ErrDenied
	}
	s, err := b.Registry.Lookup(ctx, c)
	var d Decision
	reason := "allow"
	switch {
	case err != nil:
		reason = "lookup_failed"
	case s.GatewayID == "" || s.TargetID == "":
		reason = "unknown_target"
	case c.Discovery && (!s.DiscoveryEnabled || s.Mode != "Personal"):
		reason = "discovery_disabled"
	case s.Mode == "None":
		reason = "no_credential"
	case s.Mode != "Personal":
		reason = "unknown_mode"
	case c.KeyID == "" || s.OwnerID == "" || s.CredentialID == "" || s.Ref == "":
		reason = "no_active_binding"
	default:
		value, err := b.Secrets.Read(ctx, s.Ref)
		if err != nil || !ValidToken(value) {
			reason = "credential_unavailable"
		} else {
			d.Bearer = value
		}
	}
	if err := b.Registry.Record(ctx, c, s, reason); err != nil || (reason != "allow" && reason != "no_credential") {
		return Decision{}, ErrDenied
	}
	return d, nil
}
