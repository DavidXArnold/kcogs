package pricing

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// isolateAWSConfig points the SDK's default chain at empty config files and
// off the instance metadata service, so only what a test sets is seen.
func isolateAWSConfig(t *testing.T) {
	t.Helper()
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	for _, name := range []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_WEB_IDENTITY_TOKEN_FILE"} {
		t.Setenv(name, "")
	}
}

func setAWSKey(t *testing.T, id, secret, session string) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", id)
	t.Setenv("AWS_SECRET_ACCESS_KEY", secret)
	t.Setenv("AWS_SESSION_TOKEN", session)
}

// priceList is a GetProducts reply holding one product with an hourly
// on-demand rate.
func priceList(usd string) string {
	product, _ := json.Marshal(map[string]any{"terms": map[string]any{"OnDemand": map[string]any{"term": map[string]any{
		"priceDimensions": map[string]any{"rate": map[string]any{
			"unit": "Hrs", "beginRange": "0", "endRange": "Inf", "pricePerUnit": map[string]any{"USD": usd},
		}},
	}}}})
	reply, _ := json.Marshal(map[string]any{"PriceList": []string{string(product)}})
	return string(reply)
}

// TestAWSSpotPriceIsTheZonesCurrentLinuxPrice asks the node's own region for
// the current Linux Spot price in its availability zone, signed with
// temporary credentials.
func TestAWSSpotPriceIsTheZonesCurrentLinuxPrice(t *testing.T) {
	isolateAWSConfig(t)
	setAWSKey(t, "TESTKEY", "fixture-secret", "fixture-session")
	var forms []url.Values
	var formsMu sync.Mutex
	var denied atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := r.ParseForm()
		formsMu.Lock()
		forms = append(forms, r.PostForm)
		formsMu.Unlock()
		if err != nil || r.Method != http.MethodPost ||
			!strings.Contains(r.Header.Get("Authorization"), "Credential=TESTKEY/") ||
			!strings.Contains(r.Header.Get("Authorization"), "/us-west-2/ec2/aws4_request") ||
			r.Header.Get("X-Amz-Security-Token") != "fixture-session" {
			http.Error(w, "unsigned, wrong region, or no session token", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		if denied.Load() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<Response><Errors><Error><Code>UnauthorizedOperation</Code><Message>You are not authorized to perform: ec2:DescribeSpotPriceHistory</Message></Error></Errors><RequestID>r</RequestID></Response>`))
			return
		}
		_, _ = w.Write([]byte(`<DescribeSpotPriceHistoryResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>r</requestId><spotPriceHistorySet>` +
			`<item><availabilityZone>us-west-2a</availabilityZone><instanceType>m5.large</instanceType><productDescription>Linux/UNIX</productDescription><spotPrice>0.041000</spotPrice><timestamp>2026-12-09T08:00:00.000Z</timestamp></item>` +
			`<item><availabilityZone>us-west-2a</availabilityZone><instanceType>m5.large</instanceType><productDescription>Linux/UNIX</productDescription><spotPrice>0.035400</spotPrice><timestamp>2026-12-10T07:00:00.000Z</timestamp></item>` +
			`</spotPriceHistorySet><nextToken/></DescribeSpotPriceHistoryResponse>`))
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lookup, err := NewAWSPriceLookup(ctx)
	require.NoError(t, err)
	lookup.ec2Endpoint = func(string) string { return server.URL }

	price, err := lookup.VM(ctx, VM{Cloud: CloudAWS, Region: "us-west-2", Zone: "us-west-2a", InstanceType: "m5.large", Spot: true})
	require.NoError(t, err)
	require.Equal(t, 0.0354, price, "the latest price change is the current price")
	require.Len(t, forms, 1)
	require.Equal(t, "DescribeSpotPriceHistory", forms[0].Get("Action"))
	require.Equal(t, "us-west-2a", forms[0].Get("AvailabilityZone"))
	require.Equal(t, "m5.large", forms[0].Get("InstanceType.1"))
	require.Equal(t, "Linux/UNIX", forms[0].Get("ProductDescription.1"))

	_, err = lookup.VM(ctx, VM{Cloud: CloudAWS, Region: "us-west-2", InstanceType: "m5.large", Spot: true})
	require.ErrorIs(t, err, ErrRateMissing, "a Spot node without a zone has no Spot price")
	require.Len(t, forms, 1, "no request is made without a zone")

	// The region label names the endpoint's host, so a label that is not a
	// host label must not send the signed request anywhere.
	_, err = lookup.VM(ctx, VM{Cloud: CloudAWS, Region: "evil.example/x", Zone: "us-west-2a", InstanceType: "m5.large", Spot: true})
	require.ErrorIs(t, err, ErrRateMissing)
	require.Len(t, forms, 1, "no request is made for a region that is not a host label")

	denied.Store(true)
	_, err = lookup.VM(ctx, VM{Cloud: CloudAWS, Region: "us-west-2", Zone: "us-west-2a", InstanceType: "m5.large", Spot: true})
	require.ErrorIs(t, err, ErrAccessDenied)
	require.ErrorContains(t, err, "ec2:DescribeSpotPriceHistory")
}

// The default chain's named profile signs every page of the query, and
// pages are followed to the end.
func TestAWSOnDemandEC2PriceSignsPagedQueriesWithTheProfile(t *testing.T) {
	isolateAWSConfig(t)
	credentials := filepath.Join(t.TempDir(), "credentials")
	require.NoError(t, os.WriteFile(credentials, []byte("[test-pricing]\naws_access_key_id = TESTPRICINGKEY\naws_secret_access_key = test-only-secret\n"), 0o600))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", credentials)
	t.Setenv("AWS_PROFILE", "test-pricing")
	var queries []string
	var queriesMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ServiceCode string
			NextToken   string
			Filters     []struct{ Field, Value string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if request.ServiceCode != "AmazonEC2" || !strings.Contains(r.Header.Get("Authorization"), "Credential=TESTPRICINGKEY/") {
			http.Error(w, "missing EC2 service or profile signature", http.StatusForbidden)
			return
		}
		queriesMu.Lock()
		queries = append(queries, request.NextToken)
		queriesMu.Unlock()
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		if request.NextToken == "" {
			_, _ = w.Write([]byte(`{"PriceList":[],"NextToken":"page-two"}`))
			return
		}
		_, _ = w.Write([]byte(priceList("0.0416")))
	}))
	t.Cleanup(server.Close)
	t.Setenv("AWS_ENDPOINT_URL_PRICING", server.URL)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lookup, err := NewAWSPriceLookup(ctx)
	require.NoError(t, err)
	price, err := lookup.VM(ctx, VM{Cloud: CloudAWS, Region: "us-east-1", InstanceType: "c6a.large"})
	require.NoError(t, err)
	require.Equal(t, 0.0416, price)
	queriesMu.Lock()
	defer queriesMu.Unlock()
	require.Equal(t, []string{"", "page-two"}, queries)
}

// The query matches the region code, so a region needs no location-name
// mapping, and only the hourly on-demand compute rate counts.
func TestEC2ListPriceLooksUpRegionalHourlyOnDemandCompute(t *testing.T) {
	var received map[string]string
	query := func(_ context.Context, filters map[string]string) ([]string, error) {
		received = filters
		return []string{`{"terms":{"Reserved":{"term":{"priceDimensions":{"rate":{"unit":"Hrs","pricePerUnit":{"USD":"0.005"}}}}},"OnDemand":{"term":{"priceDimensions":{"storage":{"unit":"GB-Mo","beginRange":"0","endRange":"Inf","pricePerUnit":{"USD":"0.12"}},"compute":{"unit":"Hrs","beginRange":"0","endRange":"Inf","pricePerUnit":{"USD":"0.0416"}}}}}}}`}, nil
	}
	price, err := ec2ListPrice(t.Context(), query, "ap-southeast-5", "t3.medium")
	require.NoError(t, err)
	require.Equal(t, 0.0416, price)
	require.Subset(t, received, map[string]string{
		"regionCode": "ap-southeast-5", "instanceType": "t3.medium", "tenancy": "Shared", "operatingSystem": "Linux",
		"preInstalledSw": "NA", "capacitystatus": "Used", "operation": "RunInstances",
	})
}

func TestEC2ListPriceNeedsOneRate(t *testing.T) {
	for name, products := range map[string][]string{
		"no products": nil,
		"conflicting rates": {
			`{"terms":{"OnDemand":{"a":{"priceDimensions":{"r":{"unit":"Hrs","beginRange":"0","endRange":"Inf","pricePerUnit":{"USD":"0.04"}}}}}}}`,
			`{"terms":{"OnDemand":{"b":{"priceDimensions":{"r":{"unit":"Hrs","beginRange":"0","endRange":"Inf","pricePerUnit":{"USD":"0.05"}}}}}}}`,
		},
		"an unreadable rate": {
			`{"terms":{"OnDemand":{"a":{"priceDimensions":{"r":{"unit":"Hrs","beginRange":"0","endRange":"Inf","pricePerUnit":{"USD":"free"}}}}}}}`,
		},
	} {
		query := func(context.Context, map[string]string) ([]string, error) { return products, nil }
		_, err := ec2ListPrice(t.Context(), query, "us-west-2", "t3.medium")
		require.ErrorIs(t, err, ErrRateMissing, name)
	}
}

// Fargate's vCPU and GiB rates are ECS products picked by usage type.
func TestFargateRatesAreTheRegionsVCPUAndMemoryRates(t *testing.T) {
	isolateAWSConfig(t)
	setAWSKey(t, "TESTKEY", "fixture-secret", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ServiceCode string
			Filters     []struct{ Field, Type, Value string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.ServiceCode != "AmazonECS" {
			http.Error(w, "expected a Fargate pricing query", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		for _, filter := range request.Filters {
			if filter.Field != "usagetype" || filter.Type != "CONTAINS" {
				continue
			}
			switch filter.Value {
			case "-Fargate-vCPU-Hours:perCPU":
				_, _ = w.Write([]byte(priceList("0.04048")))
				return
			case "-Fargate-GB-Hours":
				_, _ = w.Write([]byte(priceList("0.004445")))
				return
			}
		}
		http.Error(w, "missing Fargate usage filter", http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	t.Setenv("AWS_ENDPOINT_URL_PRICING", server.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	lookup, err := NewAWSPriceLookup(ctx)
	require.NoError(t, err)
	rates, err := lookup.Fargate(ctx, "us-east-1")
	require.NoError(t, err)
	require.Equal(t, FargateRates{CPU: 0.04048, Memory: 0.004445}, rates)
}

func TestAWSPricingFailuresSayWhetherCredentialsOrPermissionsFailed(t *testing.T) {
	isolateAWSConfig(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.Header().Set("X-Amzn-ErrorType", "AccessDeniedException")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"__type":"AccessDeniedException","message":"not authorized to perform: pricing:GetProducts"}`))
	}))
	t.Cleanup(server.Close)
	t.Setenv("AWS_ENDPOINT_URL_PRICING", server.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	_, err := NewAWSPriceLookup(ctx)
	require.ErrorIs(t, err, ErrCredentials, "no credentials anywhere in the chain")
	require.Zero(t, requests.Load(), "a lookup without credentials must not reach AWS")

	setAWSKey(t, "TESTKEY", "fixture-secret", "")
	lookup, err := NewAWSPriceLookup(ctx)
	require.NoError(t, err)
	_, err = lookup.VM(ctx, VM{Cloud: CloudAWS, Region: "us-east-1", InstanceType: "c6a.large"})
	require.ErrorIs(t, err, ErrAccessDenied)
	require.ErrorContains(t, err, "pricing:GetProducts")
	require.NotErrorIs(t, err, ErrCredentials)
}
