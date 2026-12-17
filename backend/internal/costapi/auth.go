package costapi

import (
	"context"
	"fmt"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apiserver/pkg/apis/apiserver"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authentication/authenticatorfactory"
	"k8s.io/apiserver/pkg/authentication/request/headerrequest"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	"k8s.io/apiserver/pkg/authorization/authorizerfactory"
	"k8s.io/apiserver/pkg/authorization/path"
	"k8s.io/apiserver/pkg/authorization/union"
	genericfilters "k8s.io/apiserver/pkg/endpoints/filters"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/server/dynamiccertificates"
	"k8s.io/client-go/kubernetes"
)

// The ConfigMap kube-apiserver publishes for aggregated API servers: the CA
// for client certificates, and the CA, names, and headers of the front proxy
// that forwards requests with the user's identity.
const (
	authConfigMapNamespace = "kube-system"
	authConfigMapName      = "extension-apiserver-authentication"
)

// Settings close to upstream's defaults for delegated authn and authz.
const (
	reviewCacheTTL = 10 * time.Second
	reviewTimeout  = 10 * time.Second
)

var reviewBackoff = wait.Backoff{Duration: 500 * time.Millisecond, Factor: 1.5, Jitter: 0.2, Steps: 5}

// alwaysAllowPaths need no authorization: probes.
var alwaysAllowPaths = []string{"/healthz", "/readyz", "/livez"}

// Delegation authenticates and authorizes requests by asking kube-apiserver,
// as every aggregated API server does.
type Delegation struct {
	Authenticator authenticator.Request
	Authorizer    authorizer.Authorizer
	// RequestHeader is the front proxy's configuration; authentication strips
	// its headers from requests.
	RequestHeader *authenticatorfactory.RequestHeaderConfig
}

// caLoadTimeout bounds waiting for the CAs when the delegation starts.
var caLoadTimeout = 30 * time.Second

// NewDelegation builds the authenticator and authorizer, and keeps the CAs
// and front proxy headers current, as kube-apiserver rotates them, until ctx
// is done. It fails if the authentication ConfigMap can't be read or has no
// front proxy CA, since every request kube-apiserver forwards would then be
// refused.
func NewDelegation(ctx context.Context, client kubernetes.Interface) (*Delegation, error) {
	cm, err := client.CoreV1().ConfigMaps(authConfigMapNamespace).Get(ctx, authConfigMapName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading %s/%s (the service account needs the %s/extension-apiserver-authentication-reader Role): %w",
			authConfigMapNamespace, authConfigMapName, authConfigMapNamespace, err)
	}
	if cm.Data["requestheader-client-ca-file"] == "" {
		return nil, fmt.Errorf("%s/%s has no requestheader-client-ca-file: kube-apiserver isn't set up for API aggregation",
			authConfigMapNamespace, authConfigMapName)
	}

	clientCA, err := dynamiccertificates.NewDynamicCAFromConfigMapController(
		"client-ca", authConfigMapNamespace, authConfigMapName, "client-ca-file", client)
	if err != nil {
		return nil, fmt.Errorf("watching the client CA: %w", err)
	}
	proxyCA, err := dynamiccertificates.NewDynamicCAFromConfigMapController(
		"requestheader-client-ca", authConfigMapNamespace, authConfigMapName, "requestheader-client-ca-file", client)
	if err != nil {
		return nil, fmt.Errorf("watching the front proxy CA: %w", err)
	}
	headers := headerrequest.NewRequestHeaderAuthRequestController(
		authConfigMapName, authConfigMapNamespace, client,
		"requestheader-username-headers", "requestheader-uid-headers", "requestheader-group-headers",
		"requestheader-extra-headers-prefix", "requestheader-allowed-names")
	if err := headers.RunOnce(ctx); err != nil {
		return nil, fmt.Errorf("reading the front proxy headers: %w", err)
	}
	for _, c := range []dynamiccertificates.ControllerRunner{clientCA, proxyCA, headers} {
		go c.Run(ctx, 1)
	}
	// The CA controllers fill in from their informers once those sync
	loadCtx, cancel := context.WithTimeout(ctx, caLoadTimeout)
	defer cancel()
	if err := wait.PollUntilContextCancel(loadCtx, 50*time.Millisecond, true, func(context.Context) (bool, error) {
		return len(proxyCA.CurrentCABundleContent()) > 0, nil
	}); err != nil {
		return nil, fmt.Errorf("loading the front proxy CA: %w", err)
	}

	requestHeader := &authenticatorfactory.RequestHeaderConfig{
		CAContentProvider:   proxyCA,
		UsernameHeaders:     headerrequest.StringSliceProviderFunc(headers.UsernameHeaders),
		UIDHeaders:          headerrequest.StringSliceProviderFunc(headers.UIDHeaders),
		GroupHeaders:        headerrequest.StringSliceProviderFunc(headers.GroupHeaders),
		ExtraHeaderPrefixes: headerrequest.StringSliceProviderFunc(headers.ExtraHeaderPrefixes),
		AllowedClientNames:  headerrequest.StringSliceProviderFunc(headers.AllowedClientNames),
	}
	authn, _, err := authenticatorfactory.DelegatingAuthenticatorConfig{
		// Anonymous requests are refused rather than passed to authorization
		Anonymous:                          &apiserver.AnonymousAuthConfig{Enabled: false},
		TokenAccessReviewClient:            client.AuthenticationV1(),
		TokenAccessReviewTimeout:           reviewTimeout,
		WebhookRetryBackoff:                &reviewBackoff,
		CacheTTL:                           reviewCacheTTL,
		ClientCertificateCAContentProvider: clientCA,
		RequestHeaderConfig:                requestHeader,
	}.New()
	if err != nil {
		return nil, fmt.Errorf("building the authenticator: %w", err)
	}

	authz, err := newAuthorizer(client)
	if err != nil {
		return nil, err
	}
	return &Delegation{Authenticator: authn, Authorizer: authz, RequestHeader: requestHeader}, nil
}

// newAuthorizer allows the probe paths and system:masters, and asks
// kube-apiserver with a SubjectAccessReview about everything else.
func newAuthorizer(client kubernetes.Interface) (authorizer.Authorizer, error) {
	paths, err := path.NewAuthorizer(alwaysAllowPaths)
	if err != nil {
		return nil, err
	}
	review, err := authorizerfactory.DelegatingAuthorizerConfig{
		SubjectAccessReviewClient: client.AuthorizationV1(),
		AllowCacheTTL:             reviewCacheTTL,
		DenyCacheTTL:              reviewCacheTTL,
		WebhookRetryBackoff:       &reviewBackoff,
	}.New()
	if err != nil {
		return nil, fmt.Errorf("building the authorizer: %w", err)
	}
	return union.New(
		union.NamedAuthorizer{AuthorizerName: "paths", Authorizer: paths},
		union.NamedAuthorizer{AuthorizerName: "masters", Authorizer: authorizerfactory.NewPrivilegedGroups("system:masters")},
		union.NamedAuthorizer{AuthorizerName: "kube-apiserver", Authorizer: review},
	)
}

// statusCodecs encode the Status errors authentication and authorization
// write.
var statusCodecs = func() runtime.NegotiatedSerializer {
	scheme := runtime.NewScheme()
	metav1.AddToGroupVersion(scheme, schema.GroupVersion{Version: "v1"})
	return serializer.NewCodecFactory(scheme).WithoutConversion()
}()

// Secure puts authentication and authorization in front of a handler, with
// the filters kube-apiserver itself uses. Authorization sees the verb,
// resource, and namespace of each request, so Kubernetes RBAC on
// cost.kcogs.io applies as for any built-in resource.
func Secure(handler http.Handler, authn authenticator.Request, authz authorizer.UnconditionalAuthorizer, requestHeader *authenticatorfactory.RequestHeaderConfig) http.Handler {
	handler = genericfilters.WithAuthorization(handler, authz, statusCodecs)
	handler = genericfilters.WithAuthentication(handler, authn, genericfilters.Unauthorized(statusCodecs), nil, requestHeader)
	return genericfilters.WithRequestInfo(handler, &request.RequestInfoFactory{
		APIPrefixes:          sets.NewString("api", "apis"),
		GrouplessAPIPrefixes: sets.NewString("api"),
	})
}
