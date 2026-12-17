// Package costapitest fakes the parts of kube-apiserver an aggregated API
// server talks to: the authentication ConfigMap, TokenReviews, and
// SubjectAccessReviews.
package costapitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	authenticationv1client "k8s.io/client-go/kubernetes/typed/authentication/v1"
	authorizationv1client "k8s.io/client-go/kubernetes/typed/authorization/v1"
	"k8s.io/client-go/rest"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/testcerts"
)

// AuthConfigMap is kube-system/extension-apiserver-authentication as
// kube-apiserver publishes it, with the front proxy allowed as
// "front-proxy-client".
func AuthConfigMap(clientCA, proxyCA []byte) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "extension-apiserver-authentication"},
		Data: map[string]string{
			"client-ca-file":                     string(clientCA),
			"requestheader-client-ca-file":       string(proxyCA),
			"requestheader-username-headers":     `["X-Remote-User"]`,
			"requestheader-group-headers":        `["X-Remote-Group"]`,
			"requestheader-extra-headers-prefix": `["X-Remote-Extra-"]`,
			"requestheader-allowed-names":        `["front-proxy-client"]`,
		},
	}
}

// Cluster is a fake kube-apiserver.
type Cluster struct {
	// Client reads ConfigMaps from ConfigMaps and sends reviews to the fake
	// review server.
	Client kubernetes.Interface
	// ConfigMaps holds the authentication ConfigMap; update it to rotate CAs.
	ConfigMaps *fake.Clientset
	ClientCA   *testcerts.CA
	ProxyCA    *testcerts.CA
	// Tokens are the bearer tokens TokenReviews accept, and their users.
	Tokens map[string]authenticationv1.UserInfo
	// Allow answers SubjectAccessReviews. By default it allows the
	// payments namespace.
	Allow func(authorizationv1.SubjectAccessReviewSpec) bool

	mu   sync.Mutex
	sars []authorizationv1.SubjectAccessReviewSpec
}

// reviewClient takes ConfigMaps from a fake clientset and sends reviews to
// a server: the delegating authenticator and authorizer post reviews
// directly, past a fake clientset's reactors.
type reviewClient struct {
	*fake.Clientset
	reviews kubernetes.Interface
}

func (r reviewClient) AuthenticationV1() authenticationv1client.AuthenticationV1Interface {
	return r.reviews.AuthenticationV1()
}

func (r reviewClient) AuthorizationV1() authorizationv1client.AuthorizationV1Interface {
	return r.reviews.AuthorizationV1()
}

// NewCluster starts a fake kube-apiserver that accepts "alice-token" for
// alice in group team-payments.
func NewCluster(t testing.TB) *Cluster {
	t.Helper()
	c := &Cluster{
		ClientCA: testcerts.NewCA(t, "cluster-ca"),
		ProxyCA:  testcerts.NewCA(t, "front-proxy-ca"),
		Tokens:   map[string]authenticationv1.UserInfo{"alice-token": {Username: "alice", Groups: []string{"team-payments"}}},
		Allow: func(spec authorizationv1.SubjectAccessReviewSpec) bool {
			return spec.ResourceAttributes != nil && spec.ResourceAttributes.Namespace == "payments"
		},
	}
	c.ConfigMaps = fake.NewClientset(AuthConfigMap(c.ClientCA.PEM, c.ProxyCA.PEM))

	reviews := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/authentication.k8s.io/v1/tokenreviews":
			var review authenticationv1.TokenReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			c.mu.Lock()
			u, ok := c.Tokens[review.Spec.Token]
			c.mu.Unlock()
			review.Status = authenticationv1.TokenReviewStatus{Authenticated: ok, User: u}
			review.APIVersion, review.Kind = "authentication.k8s.io/v1", "TokenReview"
			json.NewEncoder(w).Encode(review)
		case "/apis/authorization.k8s.io/v1/subjectaccessreviews":
			var review authorizationv1.SubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			c.mu.Lock()
			c.sars = append(c.sars, review.Spec)
			allow := c.Allow(review.Spec)
			c.mu.Unlock()
			review.Status = authorizationv1.SubjectAccessReviewStatus{Allowed: allow}
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
			json.NewEncoder(w).Encode(review)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(reviews.Close)
	reviewsClient, err := kubernetes.NewForConfig(&rest.Config{Host: reviews.URL})
	if err != nil {
		t.Fatal(err)
	}
	c.Client = reviewClient{Clientset: c.ConfigMaps, reviews: reviewsClient}
	return c
}

// SetAllow replaces the SubjectAccessReview policy.
func (c *Cluster) SetAllow(allow func(authorizationv1.SubjectAccessReviewSpec) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Allow = allow
}

// LastSAR is the most recent SubjectAccessReview.
func (c *Cluster) LastSAR() authorizationv1.SubjectAccessReviewSpec {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sars[len(c.sars)-1]
}

// SARCount is how many SubjectAccessReviews were asked.
func (c *Cluster) SARCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sars)
}
