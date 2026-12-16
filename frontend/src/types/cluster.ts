export interface ContextInfo {
  name: string;
  cluster: string;
  isCurrent: boolean;
}

export interface KubeconfigResponse {
  filename: string;
  contexts: ContextInfo[];
}

export interface ClusterInfo {
  name: string;
  context: string;
  status: string;
}

export interface ClustersResponse {
  clusters: ClusterInfo[];
}

// How this kcogs is set up, from GET /api/v1/config
export interface SettingsResponse {
  version: string;
  // kcogs reads the cluster it runs in
  inCluster: boolean;
  // The UI may upload kubeconfigs and connect, disconnect, or remove clusters
  allowClusterChanges: boolean;
}
