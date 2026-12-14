package broker

import (
	"context"
	"errors"
	"testing"
)

type fixture struct {
	SecretStore
	selection                     Selection
	value, reason                 string
	reads                         int
	readErr, recordErr, lookupErr error
}

func (f *fixture) Lookup(context.Context, Call) (Selection, error) { return f.selection, f.lookupErr }
func (f *fixture) Record(_ context.Context, _ Call, _ Selection, reason string) error {
	f.reason = reason
	return f.recordErr
}
func (f *fixture) Read(_ context.Context, ref string) (string, error) {
	f.reads++
	if ref != "pinned" {
		return "", errors.New("wrong reference")
	}
	return f.value, f.readErr
}

func TestCheck(t *testing.T) {
	down := errors.New("unavailable")
	for _, tc := range []struct {
		name   string
		change func(*fixture, *Call)
		reason string
		reads  int
		allow  bool
	}{
		{"bound", func(*fixture, *Call) {}, "allow", 1, true},
		{"discovery", func(f *fixture, c *Call) {
			c.Discovery, c.Operation, f.selection.DiscoveryEnabled = true, "", true
		}, "allow", 1, true},
		{"discovery disabled", func(_ *fixture, c *Call) {
			c.Discovery, c.Operation = true, ""
		}, "discovery_disabled", 0, false},
		{"public discovery", func(f *fixture, c *Call) {
			c.Discovery, c.Operation, f.selection.Mode = true, "", "None"
		}, "discovery_disabled", 0, false},
		{"discovery with tool", func(_ *fixture, c *Call) { c.Discovery = true }, "", 0, false},
		{"call without tool", func(_ *fixture, c *Call) { c.Operation = "" }, "", 0, false},
		{"public", func(f *fixture, c *Call) { f.selection.Mode = "None"; c.KeyID = "" }, "no_credential", 0, true},
		{"unknown mode", func(f *fixture, _ *Call) { f.selection.Mode = "" }, "unknown_mode", 0, false},
		{"unknown target", func(f *fixture, _ *Call) { f.selection.TargetID = "" }, "unknown_target", 0, false},
		{"missing key", func(_ *fixture, c *Call) { c.KeyID = "" }, "no_active_binding", 0, false},
		{"missing owner", func(f *fixture, _ *Call) { f.selection.OwnerID = "" }, "no_active_binding", 0, false},
		{"no binding", func(f *fixture, _ *Call) { f.selection.CredentialID = "" }, "no_active_binding", 0, false},
		{"unknown peer", func(_ *fixture, c *Call) { c.ClientURI = "" }, "", 0, false},
		{"failed lookup", func(f *fixture, _ *Call) { f.lookupErr = down }, "lookup_failed", 0, false},
		{"missing version", func(f *fixture, _ *Call) { f.readErr = down }, "credential_unavailable", 1, false},
		{"invalid token", func(f *fixture, _ *Call) { f.value = "x\r\nvalue" }, "credential_unavailable", 1, false},
		{"audit unavailable", func(f *fixture, _ *Call) { f.recordErr = down }, "allow", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fixture{selection: Selection{GatewayID: "g", TargetID: "t", Mode: "Personal", OwnerID: "u", CredentialID: "c", Ref: "pinned"}, value: "token"}
			c := Call{ClientURI: "spiffe://test/gw", Backend: "backend", Service: "server", Operation: "echo", KeyID: "id"}
			tc.change(f, &c)
			d, err := (Broker{Registry: f, Secrets: f}).Check(t.Context(), c)
			if (err == nil) != tc.allow || f.reads != tc.reads || f.reason != tc.reason {
				t.Fatalf("allow=%v reads=%d reason=%s", err == nil, f.reads, f.reason)
			}
			if tc.allow && tc.reads == 1 {
				if d.Bearer != "token" {
					t.Error("wrong token")
				}
			} else if d.Bearer != "" {
				t.Error("unexpected token")
			}
		})
	}
}
