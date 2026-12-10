import type { CapacityType, CloudId, PricingIssue } from '../../types/cost';

export const cloudLabels: Record<CloudId, string> = {
  aws: 'AWS',
  azure: 'Azure',
  gcp: 'GCP',
};

export const capacityLabels: Record<CapacityType, string> = {
  'on-demand': 'On-demand',
  spot: 'Spot',
  fargate: 'Fargate',
};

// Short label for an unpriced node's cost cell
export const issueLabels: Record<PricingIssue, string> = {
  unsupported: 'No list price',
  unconfigured: 'Not configured',
  credentials: 'Credentials',
  'access-denied': 'Access denied',
  'rate-missing': 'No rate',
  'request-failed': 'Request failed',
  pending: 'Loading',
};

// What to do about an issue, specific to the cloud where it matters
export function issueHint(issue: PricingIssue, cloud?: CloudId): string {
  switch (issue) {
    case 'unsupported':
      return 'No public list price covers these nodes (for example Windows, GKE Autopilot, GPU, AKS virtual, or on-prem nodes).';
    case 'unconfigured':
      return cloud === 'gcp'
        ? 'Set KCOGS_GCP_API_KEY to an API key whose project has the Cloud Billing API enabled.'
        : 'Pricing for this cloud is not configured.';
    case 'credentials':
      if (cloud === 'aws') {
        return 'AWS credentials are missing, expired, or were rejected. Set AWS_PROFILE (or other AWS credentials), or run `aws sso login`; kcogs retries within a minute.';
      }
      if (cloud === 'gcp') return 'Google rejected the GCP API key in KCOGS_GCP_API_KEY.';
      return 'The credentials were rejected.';
    case 'access-denied':
      if (cloud === 'aws') {
        return 'AWS denied the pricing request. The credentials need pricing:GetProducts, and ec2:DescribeSpotPriceHistory for Spot nodes.';
      }
      if (cloud === 'gcp') {
        return "The GCP API key may not call the Cloud Billing API. Enable the API in the key's project, or lift the key's API restrictions.";
      }
      return 'The cloud denied the pricing request.';
    case 'rate-missing':
      return 'The price list has no single usable rate for these nodes, or they lack region or instance-type labels.';
    case 'request-failed':
      return 'The pricing request failed (network, throttling, or a service error). It is retried within a minute.';
    case 'pending':
      return 'Prices are still loading and will appear shortly.';
  }
}
