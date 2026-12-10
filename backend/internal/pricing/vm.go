package pricing

import (
	"fmt"
	"math"
)

// Cloud is a cloud whose public prices can price a node.
type Cloud string

const (
	CloudAWS   Cloud = "aws"
	CloudAzure Cloud = "azure"
	CloudGCP   Cloud = "gcp"
)

// VM names the compute a VM rate is for. It is also the rate's cache key.
type VM struct {
	Cloud  Cloud
	Region string
	// Zone is the availability zone, set only for AWS Spot capacity: the one
	// price that varies by zone.
	Zone         string
	InstanceType string
	// Spot is evictable capacity, billed at its cloud's Spot rate.
	Spot bool
}

// FargateRates are EKS Fargate's regional rates in USD per vCPU-hour and per
// GiB-hour.
type FargateRates struct {
	CPU    float64
	Memory float64
}

// singleHourlyRate is the one hourly USD rate the price list's rows agree on.
// No rows, rows that disagree, and invalid numbers price nothing, since
// picking one would be a guess.
func singleHourlyRate(rates []float64) (float64, error) {
	if len(rates) == 0 {
		return 0, fmt.Errorf("%w: no hourly rate was returned", ErrRateMissing)
	}
	for _, rate := range rates {
		if rate != rates[0] {
			return 0, fmt.Errorf("%w: the price list returned conflicting rates", ErrRateMissing)
		}
		if rate < 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
			return 0, fmt.Errorf("%w: the price list returned an invalid hourly USD rate", ErrRateMissing)
		}
	}
	return rates[0], nil
}
