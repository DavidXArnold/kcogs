package pricing

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAWS prices every VM at a fixed rate, counting lookups.
type fakeAWS struct {
	calls   atomic.Int32
	rate    float64
	err     error
	release chan struct{}
}

func (f *fakeAWS) VM(ctx context.Context, _ VM) (float64, error) {
	f.calls.Add(1)
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return f.rate, f.err
}

func (f *fakeAWS) Fargate(context.Context, string) (FargateRates, error) {
	f.calls.Add(1)
	return FargateRates{CPU: f.rate, Memory: f.rate / 10}, f.err
}

func testService(aws *fakeAWS, openErr error) (*Service, *time.Time, *atomic.Int32) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var opens atomic.Int32
	service := &Service{
		ttl: time.Hour,
		now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		openAWS: func(context.Context) (awsRates, error) {
			opens.Add(1)
			if openErr != nil {
				return nil, openErr
			}
			return aws, nil
		},
	}
	return service, &now, &opens
}

var m5 = VM{Cloud: CloudAWS, Region: "us-east-1", InstanceType: "m5.large"}

// Concurrent callers asking for the same VM share one lookup, and its rate
// answers until the TTL passes.
func TestServiceLooksUpEachVMOncePerTTL(t *testing.T) {
	aws := &fakeAWS{rate: 0.096, release: make(chan struct{})}
	service, now, _ := testService(aws, nil)

	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			rate, err := service.VMRate(t.Context(), m5)
			assert.NoError(t, err)
			assert.Equal(t, 0.096, rate)
		})
	}
	require.Eventually(t, func() bool { return aws.calls.Load() == 1 }, time.Second, time.Millisecond)
	close(aws.release)
	wg.Wait()
	require.EqualValues(t, 1, aws.calls.Load())

	*now = now.Add(59 * time.Minute)
	_, err := service.VMRate(t.Context(), m5)
	require.NoError(t, err)
	require.EqualValues(t, 1, aws.calls.Load(), "a rate answers until its TTL")

	*now = now.Add(time.Minute)
	_, err = service.VMRate(t.Context(), m5)
	require.NoError(t, err)
	require.EqualValues(t, 2, aws.calls.Load(), "an expired rate is looked up again")
}

// A failure answers for a minute, so each refresh doesn't repeat it.
func TestServiceKeepsFailuresBriefly(t *testing.T) {
	aws := &fakeAWS{err: errors.Join(ErrAccessDenied, errors.New("pricing:GetProducts"))}
	service, now, _ := testService(aws, nil)

	for range 3 {
		_, err := service.VMRate(t.Context(), m5)
		require.ErrorIs(t, err, ErrAccessDenied)
	}
	require.EqualValues(t, 1, aws.calls.Load())

	*now = now.Add(failureTTL)
	aws.err = nil
	_, err := service.VMRate(t.Context(), m5)
	require.NoError(t, err)
	require.EqualValues(t, 2, aws.calls.Load())
}

// A caller whose deadline ends first is told the price is loading; the
// lookup runs on and the next caller gets its rate.
func TestServiceLookupOutlivesTheCallerThatStartedIt(t *testing.T) {
	aws := &fakeAWS{rate: 0.096, release: make(chan struct{})}
	service, _, _ := testService(aws, nil)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := service.VMRate(ctx, m5)
	require.ErrorIs(t, err, ErrPricesLoading)
	require.Equal(t, IssuePending, IssueOf(err))

	close(aws.release)
	rate, err := service.VMRate(t.Context(), m5)
	require.NoError(t, err)
	require.Equal(t, 0.096, rate)
	require.EqualValues(t, 1, aws.calls.Load(), "the second caller shares the running lookup")
}

// AWS is opened on first use, and a failure to load credentials answers for
// a while before they are loaded again (after `aws sso login`, say).
func TestServiceOpensAWSOnFirstUseAndRetriesCredentials(t *testing.T) {
	service, now, opens := testService(&fakeAWS{rate: 0.1}, errors.Join(ErrCredentials, errors.New("no SSO session")))
	require.Zero(t, opens.Load(), "nothing is opened until a price is asked for")

	_, err := service.VMRate(t.Context(), m5)
	require.ErrorIs(t, err, ErrCredentials)
	_, err = service.FargateRates(t.Context(), "us-east-1")
	require.ErrorIs(t, err, ErrCredentials)
	require.EqualValues(t, 1, opens.Load())

	*now = now.Add(awsRetryDelay)
	service.openAWS = func(context.Context) (awsRates, error) { opens.Add(1); return &fakeAWS{rate: 0.1}, nil }
	rates, err := service.FargateRates(t.Context(), "us-east-1")
	require.NoError(t, err)
	require.Equal(t, 0.1, rates.CPU)
	require.EqualValues(t, 2, opens.Load())
}

func TestServiceNeedsAKeyForGCP(t *testing.T) {
	service := NewService(Options{CacheTTL: time.Hour})
	_, err := service.VMRate(t.Context(), VM{Cloud: CloudGCP, Region: "us-central1", InstanceType: "n2-standard-4"})
	require.ErrorIs(t, err, ErrUnconfigured)
	require.Equal(t, IssueUnconfigured, IssueOf(err))
}
