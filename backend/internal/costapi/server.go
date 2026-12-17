package costapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"k8s.io/apiserver/pkg/server/dynamiccertificates"
)

// SecureServer serves the API over TLS, reloading its certificate when the
// files change, as they do when cert-manager renews it.
type SecureServer struct {
	server *http.Server
	cert   *dynamiccertificates.DynamicCertKeyPairContent

	mu       sync.Mutex
	lastCert []byte
	lastKey  []byte
	parsed   *tls.Certificate
}

// NewSecureServer reads the certificate and key, which must exist and match.
func NewSecureServer(certFile, keyFile string, handler http.Handler) (*SecureServer, error) {
	cert, err := dynamiccertificates.NewDynamicServingContentFromFiles("serving-cert", certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("reading the serving certificate: %w", err)
	}
	s := &SecureServer{cert: cert}
	if _, err := s.certificate(nil); err != nil {
		return nil, err
	}
	s.server = &http.Server{
		Handler: handler,
		TLSConfig: &tls.Config{
			MinVersion:     tls.VersionTLS12,
			GetCertificate: s.certificate,
			// Ask for a client certificate without verifying it here: the
			// authenticator checks it against the front proxy's or the
			// cluster's CA, which kube-apiserver can rotate.
			ClientAuth: tls.RequestClientCert,
		},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       90 * time.Second,
	}
	return s, nil
}

// certificate is the current serving certificate, parsed again only when the
// files' content has changed.
func (s *SecureServer) certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	certPEM, keyPEM := s.cert.CurrentCertKeyContent()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parsed != nil && bytes.Equal(certPEM, s.lastCert) && bytes.Equal(keyPEM, s.lastKey) {
		return s.parsed, nil
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("parsing the serving certificate: %w", err)
	}
	s.lastCert, s.lastKey, s.parsed = certPEM, keyPEM, &pair
	return s.parsed, nil
}

// Serve serves on the listener until ctx is done, then shuts down within
// shutdownTimeout. It returns nil after a clean shutdown.
func (s *SecureServer) Serve(ctx context.Context, listener net.Listener, shutdownTimeout time.Duration) error {
	go s.cert.Run(ctx, 1)
	served := make(chan error, 1)
	go func() { served <- s.server.ServeTLS(listener, "", "") }()
	select {
	case err := <-served:
		return fmt.Errorf("serving the aggregated API: %w", err)
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := s.server.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("shutting down the aggregated API: %w", err)
	}
	return nil
}
