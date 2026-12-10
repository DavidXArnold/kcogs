package pricing

import "errors"

// Pricing failures wrap one of these so callers can tell the user what to fix;
// the wrapped cause keeps the cloud's detail for the log.
var (
	// ErrCredentials means the cloud's credentials could not be loaded, or the
	// cloud rejected the AWS credentials or GCP API key.
	ErrCredentials = errors.New("the cloud's credentials are unavailable or were rejected")
	// ErrAccessDenied means the cloud accepted the credentials but denied the
	// pricing request.
	ErrAccessDenied = errors.New("the cloud denied the pricing request")
	// ErrRateMissing means the price list returned no single usable hourly rate.
	ErrRateMissing = errors.New("the price list has no usable rate")
	// ErrPricesLoading means the caller's deadline ended while a price lookup
	// was still running. It is not a failure: the lookup continues, and a
	// later call gets its result.
	ErrPricesLoading = errors.New("the price list is still loading")
	// ErrUnconfigured means pricing for the cloud needs settings it does not
	// have, such as a GCP API key.
	ErrUnconfigured = errors.New("pricing for this cloud is not configured")
)

// Issue says why a node has no price, so the UI can say what to fix.
type Issue string

const (
	// IssueUnsupported: no public list price covers the node, such as a
	// Windows node, a GKE Autopilot node, or a node outside AWS, Azure and GCP.
	IssueUnsupported Issue = "unsupported"
	// IssueUnconfigured: the node's cloud needs settings, such as a GCP API key.
	IssueUnconfigured Issue = "unconfigured"
	// IssueCredentials: the cloud's credentials are missing or were rejected.
	IssueCredentials Issue = "credentials"
	// IssueAccessDenied: the cloud denied the pricing request.
	IssueAccessDenied Issue = "access-denied"
	// IssueRateMissing: the price list has no single usable rate for the node,
	// or the node lacks the labels a lookup needs.
	IssueRateMissing Issue = "rate-missing"
	// IssueRequestFailed: network, throttling, timeout, or a pricing service
	// failure.
	IssueRequestFailed Issue = "request-failed"
	// IssuePending: the price list is still loading.
	IssuePending Issue = "pending"
)

// IssueOf classifies a pricing failure.
func IssueOf(err error) Issue {
	switch {
	case errors.Is(err, ErrPricesLoading):
		return IssuePending
	case errors.Is(err, ErrUnconfigured):
		return IssueUnconfigured
	case errors.Is(err, ErrCredentials):
		return IssueCredentials
	case errors.Is(err, ErrAccessDenied):
		return IssueAccessDenied
	case errors.Is(err, ErrRateMissing):
		return IssueRateMissing
	default:
		return IssueRequestFailed
	}
}
