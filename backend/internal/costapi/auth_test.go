package costapi

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/costapi/costapitest"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/testcerts"
)

// whoami answers with the user the request was authenticated as.
var whoami = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	u, ok := request.UserFrom(r.Context())
	if !ok {
		http.Error(w, "no user", http.StatusInternalServerError)
		return
	}
	fmt.Fprintf(w, "%s %s", u.GetName(), strings.Join(u.GetGroups(), ","))
})

// --- Secure with fake authentication and authorization ---

type headerAuthenticator struct{}

// AuthenticateRequest takes the user from a test header.
func (headerAuthenticator) AuthenticateRequest(r *http.Request) (*authenticator.Response, bool, error) {
	name := r.Header.Get("Test-User")
	if name == "" {
		return nil, false, nil
	}
	return &authenticator.Response{User: &user.DefaultInfo{Name: name}}, true, nil
}

type recordingAuthorizer struct {
	mu    sync.Mutex
	seen  []authorizer.Attributes
	allow func(authorizer.Attributes) bool
}

func (a *recordingAuthorizer) Authorize(_ context.Context, attrs authorizer.Attributes) (authorizer.Decision, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seen = append(a.seen, attrs)
	if a.allow(attrs) {
		return authorizer.DecisionAllow, "", nil
	}
	return authorizer.DecisionNoOpinion, "not in the test's policy", nil
}

func (a *recordingAuthorizer) last() authorizer.Attributes {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.seen[len(a.seen)-1]
}

func serve(t *testing.T, h http.Handler, method, path, user string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if user != "" {
		req.Header.Set("Test-User", user)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSecureRefusesAnonymousRequests(t *testing.T) {
	authz := &recordingAuthorizer{allow: func(authorizer.Attributes) bool { return true }}
	h := Secure(handler(), headerAuthenticator{}, authz, nil)

	rec := serve(t, h, http.MethodGet, base+"/clustercosts", "")
	requireStatus(t, rec, http.StatusUnauthorized, metav1.StatusReasonUnauthorized)
	require.Empty(t, authz.seen, "never reaches authorization")
}

func TestSecureAsksAuthorizationAboutEachRequest(t *testing.T) {
	authz := &recordingAuthorizer{allow: func(a authorizer.Attributes) bool {
		return a.GetUser().GetName() == "alice" && a.GetNamespace() == "payments"
	}}
	h := Secure(handler(), headerAuthenticator{}, authz, nil)

	rec := serve(t, h, http.MethodGet, base+"/namespaces/payments/workloadcosts", "alice")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	attrs := authz.last()
	require.Equal(t, "list", attrs.GetVerb())
	require.Equal(t, "cost.kcogs.io", attrs.GetAPIGroup())
	require.Equal(t, "v1alpha1", attrs.GetAPIVersion())
	require.Equal(t, "workloadcosts", attrs.GetResource())
	require.Equal(t, "payments", attrs.GetNamespace())
	require.True(t, attrs.IsResourceRequest())

	rec = serve(t, h, http.MethodGet, base+"/namespaces/payments/workloadcosts/checkout.pod", "alice")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "get", authz.last().GetVerb())
	require.Equal(t, "checkout.pod", authz.last().GetName())

	// Another namespace, or every namespace, is a different question
	status := requireStatus(t, serve(t, h, http.MethodGet, base+"/namespaces/batch/workloadcosts", "alice"), http.StatusForbidden, metav1.StatusReasonForbidden)
	require.Contains(t, status.Message, `User "alice" cannot list resource "workloadcosts" in API group "cost.kcogs.io" in the namespace "batch"`)
	requireStatus(t, serve(t, h, http.MethodGet, base+"/workloadcosts", "alice"), http.StatusForbidden, metav1.StatusReasonForbidden)
	require.Equal(t, "", authz.last().GetNamespace())

	// Cluster-scoped resources have no namespace to grant
	requireStatus(t, serve(t, h, http.MethodGet, base+"/clustercosts", "alice"), http.StatusForbidden, metav1.StatusReasonForbidden)

	// Watch is authorized as watch, then refused by the handler
	authz.allow = func(authorizer.Attributes) bool { return true }
	requireStatus(t, serve(t, h, http.MethodGet, base+"/workloadcosts?watch=true", "alice"), http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed)
	require.Equal(t, "watch", authz.last().GetVerb())

	// Discovery is a non-resource request
	require.Equal(t, http.StatusOK, serve(t, h, http.MethodGet, base, "alice").Code)
	require.False(t, authz.last().IsResourceRequest())
	require.Equal(t, base, authz.last().GetPath())
}

// --- NewDelegation with a fake kube-apiserver ---

func fakeCluster(t *testing.T) *costapitest.Cluster {
	return costapitest.NewCluster(t)
}

// tlsServer serves the secured handler over TLS, asking for client
// certificates as SecureServer does.
func tlsServer(t *testing.T, d *Delegation, h http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(Secure(h, d.Authenticator, d.Authorizer, d.RequestHeader))
	server.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func call(t *testing.T, server *httptest.Server, path string, cert *testcerts.Pair, headers map[string]string) (int, string) {
	t.Helper()
	client := server.Client()
	if cert != nil {
		transport := client.Transport.(*http.Transport).Clone()
		transport.TLSClientConfig.Certificates = []tls.Certificate{cert.TLS(t)}
		client = &http.Client{Transport: transport}
	}
	req, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
	require.NoError(t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func newDelegation(t *testing.T, c *costapitest.Cluster) *Delegation {
	t.Helper()
	d, err := NewDelegation(t.Context(), c.Client)
	require.NoError(t, err)
	return d
}

func TestDelegatedBearerTokens(t *testing.T) {
	c := fakeCluster(t)
	server := tlsServer(t, newDelegation(t, c), handler())

	code, _ := call(t, server, base+"/namespaces/payments/workloadcosts", nil, map[string]string{"Authorization": "Bearer alice-token"})
	require.Equal(t, http.StatusOK, code)
	sar := c.LastSAR()
	require.Equal(t, "alice", sar.User)
	require.Equal(t, []string{"team-payments", "system:authenticated"}, sar.Groups)
	require.Equal(t, &authorizationv1.ResourceAttributes{
		Namespace: "payments", Verb: "list", Group: "cost.kcogs.io", Version: "v1alpha1", Resource: "workloadcosts",
	}, sar.ResourceAttributes)

	code, body := call(t, server, base+"/namespaces/batch/workloadcosts", nil, map[string]string{"Authorization": "Bearer alice-token"})
	require.Equal(t, http.StatusForbidden, code, body)

	code, _ = call(t, server, base+"/clustercosts", nil, map[string]string{"Authorization": "Bearer stolen-token"})
	require.Equal(t, http.StatusUnauthorized, code)

	code, _ = call(t, server, base+"/clustercosts", nil, nil)
	require.Equal(t, http.StatusUnauthorized, code, "anonymous requests are refused")
}

func TestDelegatedFrontProxy(t *testing.T) {
	c := fakeCluster(t)
	server := tlsServer(t, newDelegation(t, c), whoami)
	proxy := c.ProxyCA.Client(t, "front-proxy-client")
	forwarded := map[string]string{"X-Remote-User": "bob", "X-Remote-Group": "team-payments"}

	// kube-apiserver forwards the user it authenticated in headers, proven by
	// its front proxy client certificate
	code, body := call(t, server, base+"/namespaces/payments/workloadcosts", &proxy, forwarded)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "bob team-payments,system:authenticated", body)
	require.Equal(t, "bob", c.LastSAR().User)

	// The same headers without the proxy's certificate prove nothing
	code, _ = call(t, server, base+"/namespaces/payments/workloadcosts", nil, forwarded)
	require.Equal(t, http.StatusUnauthorized, code)

	// Nor with a certificate from the right CA but not an allowed name
	impostor := c.ProxyCA.Client(t, "someone-else")
	code, _ = call(t, server, base+"/namespaces/payments/workloadcosts", &impostor, forwarded)
	require.Equal(t, http.StatusUnauthorized, code)

	// Nor with an allowed name signed by another CA
	rogue := testcerts.NewCA(t, "rogue").Client(t, "front-proxy-client")
	code, _ = call(t, server, base+"/namespaces/payments/workloadcosts", &rogue, forwarded)
	require.Equal(t, http.StatusUnauthorized, code)

	// Forwarded headers don't override a bearer token's user
	code, body = call(t, server, base+"/namespaces/payments/workloadcosts", nil,
		map[string]string{"Authorization": "Bearer alice-token", "X-Remote-User": "system:admin"})
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "alice team-payments,system:authenticated", body)
}

func TestDelegatedClientCertificates(t *testing.T) {
	c := fakeCluster(t)
	server := tlsServer(t, newDelegation(t, c), whoami)

	carol := c.ClientCA.Client(t, "carol", "devs")
	code, body := call(t, server, base+"/namespaces/payments/workloadcosts", &carol, nil)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "carol devs,system:authenticated", body)

	// system:masters skips the SubjectAccessReview, as in kube-apiserver
	admin := c.ClientCA.Client(t, "admin", "system:masters")
	before := c.SARCount()
	code, _ = call(t, server, base+"/clustercosts", &admin, nil)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, before, c.SARCount())
}

func TestDelegatedProbePathsSkipAuthorization(t *testing.T) {
	c := fakeCluster(t)
	c.SetAllow(func(authorizationv1.SubjectAccessReviewSpec) bool { return false })
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	server := tlsServer(t, newDelegation(t, c), ok)

	for _, path := range []string{"/healthz", "/readyz", "/livez"} {
		code, _ := call(t, server, path, nil, map[string]string{"Authorization": "Bearer alice-token"})
		require.Equal(t, http.StatusNoContent, code, path)
	}
	require.Zero(t, c.SARCount())
	code, _ := call(t, server, base, nil, map[string]string{"Authorization": "Bearer alice-token"})
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, &authorizationv1.NonResourceAttributes{Path: base, Verb: "get"}, c.LastSAR().NonResourceAttributes)
}

func TestDelegationFollowsCARotation(t *testing.T) {
	c := fakeCluster(t)
	server := tlsServer(t, newDelegation(t, c), whoami)

	newProxyCA := testcerts.NewCA(t, "front-proxy-ca-2")
	_, err := c.ConfigMaps.CoreV1().ConfigMaps("kube-system").Update(t.Context(), costapitest.AuthConfigMap(c.ClientCA.PEM, newProxyCA.PEM), metav1.UpdateOptions{})
	require.NoError(t, err)

	proxy := newProxyCA.Client(t, "front-proxy-client")
	forwarded := map[string]string{"X-Remote-User": "bob"}
	require.Eventually(t, func() bool {
		code, _ := call(t, server, base+"/namespaces/payments/workloadcosts", &proxy, forwarded)
		return code == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond, "the new front proxy CA is trusted")

	old := c.ProxyCA.Client(t, "front-proxy-client")
	code, _ := call(t, server, base+"/namespaces/payments/workloadcosts", &old, forwarded)
	require.Equal(t, http.StatusUnauthorized, code, "and the old one no longer is")
}

func TestNewDelegationNeedsTheAuthenticationConfigMap(t *testing.T) {
	_, err := NewDelegation(t.Context(), fake.NewClientset())
	require.ErrorContains(t, err, "kube-system/extension-apiserver-authentication")
	require.ErrorContains(t, err, "extension-apiserver-authentication-reader", "says which Role grants it")

	noProxy := costapitest.AuthConfigMap(testcerts.NewCA(t, "ca").PEM, nil)
	_, err = NewDelegation(t.Context(), fake.NewClientset(noProxy))
	require.ErrorContains(t, err, "isn't set up for API aggregation")
}

func TestNewDelegationGivesUpOnAnUnreadableCA(t *testing.T) {
	original := caLoadTimeout
	caLoadTimeout = 200 * time.Millisecond
	t.Cleanup(func() { caLoadTimeout = original })

	broken := costapitest.AuthConfigMap(nil, []byte("not a certificate"))
	_, err := NewDelegation(t.Context(), fake.NewClientset(broken))
	require.ErrorContains(t, err, "loading the front proxy CA")
}

func TestNewDelegationFailsOnAForbiddenHeadersRead(t *testing.T) {
	client := fake.NewClientset(costapitest.AuthConfigMap(nil, testcerts.NewCA(t, "ca").PEM))
	gets := 0
	client.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		gets++
		if gets == 1 {
			return false, nil, nil // the first read, by NewDelegation itself, succeeds
		}
		return true, nil, apierrors.NewForbidden(corev1.Resource("configmaps"), "extension-apiserver-authentication", errors.New("no"))
	})
	_, err := NewDelegation(t.Context(), client)
	require.ErrorContains(t, err, "reading the front proxy headers")
}

func TestUnauthorizedResponsesAreKubernetesStatuses(t *testing.T) {
	c := fakeCluster(t)
	server := tlsServer(t, newDelegation(t, c), handler())
	code, body := call(t, server, base+"/clustercosts", nil, nil)
	require.Equal(t, http.StatusUnauthorized, code)
	var status metav1.Status
	require.NoError(t, json.Unmarshal([]byte(body), &status))
	require.Equal(t, "Status", status.Kind)
	require.EqualValues(t, http.StatusUnauthorized, status.Code)
}
