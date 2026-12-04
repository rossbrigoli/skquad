// Shared Kubernetes HTTP transport for the control-plane's raw-API
// clients (CRWriter, SecretStore). Extracted from NewCRWriter (S-155)
// so every in-cluster client gets identical TLS/token handling.

package kube

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
)

// newK8sTLSConfig derives the TLS settings every in-cluster client uses
// (HTTP transports and the S-332 exec WebSocket dialer alike): explicit
// insecure dev opt-in, projected CA file, or system trust fallback.
func newK8sTLSConfig(cfg *config.Config) (*tls.Config, error) {
	if cfg.K8sInsecure {
		// #nosec G402 -- explicit opt-in dev mode via SKQUAD_K8S_INSECURE;
		// production paths use the projected CA branch below.
		return &tls.Config{InsecureSkipVerify: true}, nil
	}
	if cfg.K8sCAFile == "" {
		return nil, nil // system trust store (out-of-cluster dev)
	}
	pem, err := os.ReadFile(cfg.K8sCAFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil // fall back to the system trust store
		}
		return nil, fmt.Errorf("kube: read CA file: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("kube: no certificates parsed from CA file %s", cfg.K8sCAFile)
	}
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

// newK8sHTTPClient builds an HTTP client honoring the control-plane's
// K8s TLS config: explicit insecure dev opt-in, projected CA file, or
// system trust store fallback for out-of-cluster dev.
func newK8sHTTPClient(cfg *config.Config) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	tlsCfg, err := newK8sTLSConfig(cfg)
	if err != nil {
		return nil, err
	}
	if tlsCfg != nil {
		transport.TLSClientConfig = tlsCfg
	}
	return &http.Client{Transport: transport}, nil
}
