export interface CostResponse {
  timestamp: string;
  algorithm: AlgorithmMeta;
  // Hourly cost of every priced node; unpriced nodes are in no total
  totalCost: number;
  currency: string;
  clusters?: ClusterCost[];
  namespaces?: NamespaceCost[];
  workloads?: WorkloadCost[];
  nodes?: NodeCost[];
  pods?: PodCost[];
  unpricedNodes: number;
  pricingIssues?: PricingIssueSummary[];
  // Set while a price list is still loading; ask again shortly
  pricingPending?: boolean;
  filters: AppliedFilters;
}

export type CloudId = 'aws' | 'azure' | 'gcp';

export type CapacityType = 'on-demand' | 'spot' | 'fargate';

export type PricingIssue =
  | 'unsupported'
  | 'unconfigured'
  | 'credentials'
  | 'access-denied'
  | 'rate-missing'
  | 'request-failed'
  | 'pending';

// A cluster's nodes on one cloud that have no price for the same reason
export interface PricingIssueSummary {
  cluster: string;
  cloud?: CloudId;
  issue: PricingIssue;
  nodeCount: number;
}

export interface AlgorithmMeta {
  id: string;
  name: string;
  params?: Record<string, unknown>;
}

export interface ClusterCost {
  name: string;
  region: string;
  clouds?: CloudId[];
  totalCost: number;
  idleCost: number;
  nodeCount: number;
  unpricedNodeCount: number;
  podCount: number;
  namespaceCount: number;
}

export interface NamespaceCost {
  cluster: string;
  namespace: string;
  totalCost: number;
  podCount: number;
  isIdle?: boolean;
}

export interface WorkloadCost {
  cluster: string;
  namespace: string;
  name: string;
  kind: string;
  totalCost: number;
  podCount: number;
  isIdle?: boolean;
}

export interface PodCost {
  cluster: string;
  namespace: string;
  workload: string;
  workloadKind: string;
  name: string;
  node: string;
  cost: number;
  cpuRequest: string;
  memRequest: string;
}

export interface NodeCost {
  cluster: string;
  name: string;
  instanceType: string;
  region: string;
  zone?: string;
  cloud?: CloudId;
  capacity?: CapacityType;
  // null when the node has no price, which is not the same as costing nothing
  hourlyCost: number | null;
  pricingIssue?: PricingIssue;
  podCount: number;
  cpuCapacity: string;
  memCapacity: string;
  cpuCapacityRaw: number;
  memCapacityRaw: number;
}

export interface AppliedFilters {
  clusters?: string[];
  namespaces?: string[];
  workloads?: string[];
}

export interface AlgorithmDTO {
  id: string;
  name: string;
  description: string;
  defaultParams: Record<string, unknown>;
  isDefault: boolean;
}

export interface AlgorithmListResponse {
  algorithms: AlgorithmDTO[];
  default: string;
}

export interface CostFilters {
  clusters?: string[];
  namespaces?: string[];
  algorithm?: string;
}
