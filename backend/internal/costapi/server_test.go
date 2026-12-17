package costapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/testcerts"
)

// peerCerts answers with how many client certificates the request carried.
var peerCerts = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	fmt.Fprint(w, len(r.TLS.PeerCertificates))
})

func httpsGet(t *testing.T, addr string, roots *x509.CertPool, cert *testcerts.Pair) (string, error) {
	t.Helper()
	config := &tls.Config{RootCAs: roots}
	if cert != nil {
		config.Certificates = []tls.Certificate{cert.TLS(t)}
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: config}, Timeout: 5 * time.Second}
	resp, err := client.Get("https://" + addr + "/")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return string(body), err
}

// startSecure serves h with a certificate from ca until the test ends.
func startSecure(t *testing.T, ca *testcerts.CA, h http.Handler) (string, string, string, <-chan error, context.CancelFunc) {
	t.Helper()
	certFile, keyFile := ca.Server(t).WriteFiles(t, t.TempDir())
	server, err := NewSecureServer(certFile, keyFile, h)
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, listener, time.Second) }()
	return listener.Addr().String(), certFile, keyFile, done, cancel
}

func TestNewSecureServerNeedsAMatchingCertificateAndKey(t *testing.T) {
	_, err := NewSecureServer("/nonexistent/tls.crt", "/nonexistent/tls.key", peerCerts)
	require.ErrorContains(t, err, "reading the serving certificate")

	ca := testcerts.NewCA(t, "ca")
	certFile, _ := ca.Server(t).WriteFiles(t, t.TempDir())
	_, otherKey := ca.Server(t).WriteFiles(t, t.TempDir())
	_, err = NewSecureServer(certFile, otherKey, peerCerts)
	require.Error(t, err)
}

func TestSecureServerServesTLSAndPassesClientCertificates(t *testing.T) {
	ca := testcerts.NewCA(t, "serving-ca")
	addr, _, _, done, cancel := startSecure(t, ca, peerCerts)

	body, err := httpsGet(t, addr, ca.Pool(), nil)
	require.NoError(t, err)
	require.Equal(t, "0", body, "a client certificate is optional")

	// Any CA's client certificate reaches the handler: the authenticator,
	// not TLS, decides whether to trust it
	client := testcerts.NewCA(t, "some-ca").Client(t, "proxy")
	body, err = httpsGet(t, addr, ca.Pool(), &client)
	require.NoError(t, err)
	require.Equal(t, "1", body)

	_, err = tls.Dial("tcp", addr, &tls.Config{RootCAs: ca.Pool(), MaxVersion: tls.VersionTLS11})
	require.Error(t, err, "TLS 1.1 and older are refused")

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err, "a clean shutdown")
	case <-time.After(5 * time.Second):
		t.Fatal("Serve didn't return after its context was cancelled")
	}
}

func TestSecureServerPicksUpANewCertificate(t *testing.T) {
	oldCA := testcerts.NewCA(t, "old-ca")
	addr, certFile, keyFile, _, _ := startSecure(t, oldCA, peerCerts)
	_, err := httpsGet(t, addr, oldCA.Pool(), nil)
	require.NoError(t, err)

	// A broken file is ignored, and the current certificate kept
	require.NoError(t, os.WriteFile(certFile, []byte("not a certificate"), 0o600))
	time.Sleep(300 * time.Millisecond)
	_, err = httpsGet(t, addr, oldCA.Pool(), nil)
	require.NoError(t, err)

	// A renewed certificate is served without a restart
	newCA := testcerts.NewCA(t, "new-ca")
	renewed := newCA.Server(t)
	require.NoError(t, os.WriteFile(keyFile, renewed.KeyPEM, 0o600))
	require.NoError(t, os.WriteFile(certFile, renewed.CertPEM, 0o600))
	require.Eventually(t, func() bool {
		_, err := httpsGet(t, addr, newCA.Pool(), nil)
		return err == nil
	}, 70*time.Second, 100*time.Millisecond)
}

func TestSecureServerReportsAFailedListener(t *testing.T) {
	ca := testcerts.NewCA(t, "ca")
	certFile, keyFile := ca.Server(t).WriteFiles(t, t.TempDir())
	server, err := NewSecureServer(certFile, keyFile, peerCerts)
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	require.ErrorContains(t, server.Serve(context.Background(), listener, time.Second), "serving the aggregated API")
}

func TestSecureServerReportsAShutdownThatTimesOut(t *testing.T) {
	ca := testcerts.NewCA(t, "ca")
	started, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	slow := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	})
	certFile, keyFile := ca.Server(t).WriteFiles(t, t.TempDir())
	server, err := NewSecureServer(certFile, keyFile, slow)
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, listener, 50*time.Millisecond) }()

	go httpsGet(t, listener.Addr().String(), ca.Pool(), nil)
	<-started
	cancel()
	require.ErrorContains(t, <-done, "shutting down the aggregated API")
}
