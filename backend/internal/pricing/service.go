package pricing

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// gcpCatalogMaxAge is how long a GCP API key's catalog is kept. Each read is
// the whole Compute Engine price list, and Google changes Spot prices at most
// once a day.
const gcpCatalogMaxAge = 6 * time.Hour

// awsRetryDelay is how long a failure to load AWS credentials answers before
// they are loaded again, so a later `aws sso login` is picked up.
const awsRetryDelay = time.Minute

// vmRates prices one cloud's Linux VMs, on demand or Spot.
type vmRates interface {
	VM(ctx context.Context, vm VM) (float64, error)
}

// awsRates prices EC2 instances and EKS Fargate capacity.
type awsRates interface {
	vmRates
	Fargate(ctx context.Context, region string) (FargateRates, error)
}

// Options configures a Service.
type Options struct {
	// CacheTTL is how long a rate is kept before it is looked up again.
	CacheTTL time.Duration
	// GCPAPIKey reads GCP prices from the Cloud Billing Catalog; without one,
	// GCP nodes report IssueUnconfigured.
	GCPAPIKey string
}

// Service prices nodes on AWS, Azure, and GCP at their public list prices.
// AWS uses the SDK's default credential chain and is opened on first use, so
// clusters on other clouds need no AWS credentials. Azure's retail prices
// need no credentials, and GCP's need an API key.
type Service struct {
	ttl     time.Duration
	now     func() time.Time
	openAWS func(context.Context) (awsRates, error)
	azure   vmRates
	gcp     *GCPPriceLookup

	awsMu      sync.Mutex
	aws        awsRates
	awsErr     error
	awsRetryAt time.Time

	vms     rateCache[VM, float64]
	fargate rateCache[string, FargateRates]

	// preloaded is closed once Preload has finished, whether or not it
	// worked, or at once when there is nothing to preload.
	preloaded   chan struct{}
	preloadOnce sync.Once
}

// NewService creates a Service. It makes no requests until a price is asked
// for or Preload is called.
func NewService(options Options) *Service {
	service := &Service{
		ttl: options.CacheTTL,
		now: time.Now,
		openAWS: func(ctx context.Context) (awsRates, error) {
			return NewAWSPriceLookup(ctx)
		},
		azure:     NewAzurePriceLookup(&http.Client{Timeout: 30 * time.Second}, AzureRetailPricesURL),
		preloaded: make(chan struct{}),
	}
	if options.GCPAPIKey != "" {
		// A catalog read outlives any one request, so the client bounds each
		// page instead.
		service.gcp = NewGCPPriceLookup(&http.Client{Timeout: time.Minute}, GCPComputeSKUsURL, options.GCPAPIKey, NewGCPCatalogCache(gcpCatalogMaxAge))
	}
	return service
}

// Preload starts reading the GCP catalog in the background, since its first
// read is a large download.
func (s *Service) Preload() {
	if s.gcp == nil {
		s.preloadOnce.Do(func() { close(s.preloaded) })
		return
	}
	go func() {
		defer s.preloadOnce.Do(func() { close(s.preloaded) })
		ctx, cancel := context.WithTimeout(context.Background(), gcpCatalogReadTimeout)
		defer cancel()
		if err := s.gcp.LoadPrices(ctx); err != nil {
			slog.Warn("preloading GCP prices failed", "issue", IssueOf(err), "error", err)
		}
	}()
}

// Preloaded is closed once Preload has finished. A failed preload counts as
// finished: the nodes it would have priced report why they have no price.
func (s *Service) Preloaded() <-chan struct{} {
	return s.preloaded
}

// VMRate is the VM's hourly USD rate.
func (s *Service) VMRate(ctx context.Context, vm VM) (float64, error) {
	return s.vms.get(ctx, vm, s.now, s.ttl, func(ctx context.Context) (float64, error) {
		lookup, err := s.vmLookup(ctx, vm.Cloud)
		if err != nil {
			return 0, err
		}
		return lookup.VM(ctx, vm)
	})
}

// FargateRates are the region's EKS Fargate rates.
func (s *Service) FargateRates(ctx context.Context, region string) (FargateRates, error) {
	return s.fargate.get(ctx, region, s.now, s.ttl, func(ctx context.Context) (FargateRates, error) {
		lookup, err := s.awsLookup(ctx)
		if err != nil {
			return FargateRates{}, err
		}
		return lookup.Fargate(ctx, region)
	})
}

// Refresh drops every saved rate, so the next request looks them up again.
func (s *Service) Refresh() {
	s.vms.clear()
	s.fargate.clear()
}

func (s *Service) vmLookup(ctx context.Context, cloud Cloud) (vmRates, error) {
	switch cloud {
	case CloudAWS:
		return s.awsLookup(ctx)
	case CloudAzure:
		return s.azure, nil
	case CloudGCP:
		if s.gcp == nil {
			return nil, fmt.Errorf("%w: GCP prices need an API key", ErrUnconfigured)
		}
		return s.gcp, nil
	default:
		return nil, fmt.Errorf("%w: no price list covers cloud %q", ErrRateMissing, cloud)
	}
}

// awsLookup opens the AWS lookup on first use. A failure answers for
// awsRetryDelay before credentials are loaded again.
func (s *Service) awsLookup(ctx context.Context) (awsRates, error) {
	s.awsMu.Lock()
	defer s.awsMu.Unlock()
	if s.aws != nil {
		return s.aws, nil
	}
	if s.awsErr != nil && s.now().Before(s.awsRetryAt) {
		return nil, s.awsErr
	}
	lookup, err := s.openAWS(ctx)
	if err != nil {
		s.awsErr, s.awsRetryAt = err, s.now().Add(awsRetryDelay)
		return nil, err
	}
	s.aws, s.awsErr = lookup, nil
	return lookup, nil
}
