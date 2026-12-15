package transport

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
)

// GatewayTLS never falls back to server-only TLS. A local installation can
// receive its projected certificate and client CA after the Pod starts.
func GatewayTLS(cert, key, ca string, waitForFiles bool) (*tls.Config, error) {
	load := func(*tls.ClientHelloInfo) (*tls.Config, error) {
		if ca == "" {
			return nil, fmt.Errorf("GATEWAY_CA required")
		}
		return ServerTLS(cert, key, ca)
	}
	if !waitForFiles {
		return load(nil)
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert,
		GetConfigForClient: load,
	}, nil
}

func ServerTLS(cert, key, ca string) (*tls.Config, error) {
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return nil, err
	}
	c := &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}
	if ca != "" {
		pem, err := os.ReadFile(ca)
		if err != nil {
			return nil, err
		}
		c.ClientCAs = x509.NewCertPool()
		if !c.ClientCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("missing client CA")
		}
		c.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return c, nil
}
