# kcogs

Get visibility into Cost of Goods Sold in Kubernetes clusters.

It prices nodes on AWS (EKS, including Fargate), Azure (AKS), and GCP (GKE Standard only, not Autopilot), splits each node's cost among the pods on it, and shows the result by cluster, node, namespace, and workload in a web UI and a JSON API.

![kCOGS Screenshot](images/kcogs.png)

You can run kcogs two ways:

- **[Locally](#running-locally)**, reading clusters from your own kubeconfigs. Good for a quick look across many clusters.
- **[In a cluster](#running-in-a-cluster)**, as a Deployment that prices the cluster it runs in. Good for a shared, always-on view.

Both serve the same UI and [API](#api) from one binary.

## Running locally

### Prerequisites

- Go and Node (versions in `mise.toml`)
- Kubeconfig file(s) for the clusters you want to price
- Credentials for the clouds those clusters run on (see [Cloud pricing](#cloud-pricing))

### Build and run

```sh
make install                      # install Go and Node dependencies
make build                        # build the UI and embed it in backend/bin/kcogs

export AWS_PROFILE=profile_name   # credentials for the clouds you use
export KCOGS_GCP_API_KEY=your_api_key

./backend/bin/kcogs
```

Open <http://localhost:8080>.

### Connect clusters

Either:

- **In the UI:** under Cluster Configuration, choose **Browse...** and select one or more kubeconfig files. Every context is connected; click a context to disconnect or reconnect it.
- **At startup:** point `KCOGS_KUBECONFIG` at a kubeconfig and every context in it is connected when kcogs starts:

  ```sh
  KCOGS_KUBECONFIG=~/.kube/config ./backend/bin/kcogs
  ```

Locally, contexts that use an exec plugin (such as `aws eks get-token`) work as long as the plugin is installed.

### Development

Start the backend and the Vite dev server with hot reloading:

```sh
make dev
```

Open <http://localhost:3000>. The dev server forwards `/api` to the backend on port 8080.

Run the checks:

```sh
make vet                                        # go vet and staticcheck
(cd backend && go test -race -cover ./...)
(cd frontend && npm run typecheck && npm test && npm run check)
(cd frontend && npm run test:coverage)          # coverage report in frontend/coverage
```

## Running in a cluster

kcogs runs as a Deployment, reads the cluster it runs in with its service account (`--in-cluster`), and serves the UI and API on port 8080.

### Image

Build it from the repo root:

```sh
make image                                      # or: docker build -t kcogs .
make image CONTAINER_TOOL=nerdctl IMAGE=registry.example.com/kcogs:dev
```

Tagged releases (`v*`) publish `linux/amd64` and `linux/arm64` images to `ghcr.io/<owner>/kcogs`. The image is built `FROM scratch`: only the static binary and a CA bundle for the cloud price APIs, no shell. It is about 31 MB and runs as user 65532. With no shell to `kubectl exec` into, debug a pod with `kubectl debug -it <pod> --image=busybox --target=kcogs`.

### Deploy

This is a complete working example. Set `image` to an image your cluster can pull.

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: kcogs
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: kcogs
  namespace: kcogs
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: kcogs
rules:
  - apiGroups: [""]
    resources: [nodes, pods, namespaces]
    verbs: [get, list, watch]
  - apiGroups: [apps]
    resources: [replicasets, deployments, statefulsets, daemonsets]
    verbs: [get, list, watch]
  - apiGroups: [batch]
    resources: [jobs, cronjobs]
    verbs: [get, list, watch]
  - apiGroups: [argoproj.io]            # only needed for Argo Rollouts
    resources: [rollouts]
    verbs: [get, list, watch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: kcogs
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: kcogs
subjects:
  - kind: ServiceAccount
    name: kcogs
    namespace: kcogs
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: kcogs
  namespace: kcogs
spec:
  replicas: 1
  selector:
    matchLabels: { app.kubernetes.io/name: kcogs }
  template:
    metadata:
      labels: { app.kubernetes.io/name: kcogs }
    spec:
      serviceAccountName: kcogs
      terminationGracePeriodSeconds: 40   # the shutdown delay plus time for requests in flight
      securityContext:
        runAsNonRoot: true
        seccompProfile: { type: RuntimeDefault }
      containers:
        - name: kcogs
          image: ghcr.io/<owner>/kcogs:<version>
          args: [--in-cluster]
          env:
            - { name: KCOGS_CLUSTER_NAME, value: prod-us-east-1 }
            - { name: KCOGS_SHUTDOWN_DELAY_SECONDS, value: "5" }   # keep serving through rolling updates
            - name: KCOGS_GCP_API_KEY       # GKE only
              valueFrom: { secretKeyRef: { name: kcogs-gcp, key: apiKey, optional: true } }
          ports:
            - { name: http, containerPort: 8080 }
          readinessProbe: { httpGet: { path: /readyz, port: http } }
          livenessProbe: { httpGet: { path: /healthz, port: http } }
          resources:
            requests: { cpu: 50m, memory: 256Mi }   # the GCP price list is about 45 MB in memory
            limits: { memory: 512Mi }
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities: { drop: [ALL] }
```

```sh
kubectl apply -f kcogs.yaml
kubectl -n kcogs rollout status deploy/kcogs
```

### Open the UI and query the API

```sh
kubectl -n kcogs port-forward deploy/kcogs 8080:8080
```

Then open <http://localhost:8080>, or call the [API](#api):

```sh
curl -s localhost:8080/api/v1/costs/namespaces | jq '.namespaces[] | {namespace, totalCost}'
```

To reach it from other pods, add a `ClusterIP` Service in front of port 8080.

### How in-cluster mode behaves

- **Probes.** `/healthz` answers while the process is up. `/readyz` waits for two things: the GCP price list to load (only when `KCOGS_GCP_API_KEY` is set, and at most two minutes), and the cluster kcogs runs in to answer. Other connected clusters don't affect readiness.
- **Shutting down.** Kubernetes can still send a pod requests for a moment after telling it to stop, as in a rolling update. With `KCOGS_SHUTDOWN_DELAY_SECONDS` set, kcogs answers `/readyz` with `shutting down` and keeps serving for that long before closing its port. Keep the pod's `terminationGracePeriodSeconds` above the delay plus 30 seconds for requests in flight.
- **No cluster changes from the UI.** Kubeconfig uploads and connecting, disconnecting, or removing clusters are off (the API answers `403`), since anyone who can reach the UI could otherwise make kcogs use their credentials. The UI shows the connected clusters read-only. Set `KCOGS_ALLOW_CLUSTER_CHANGES=true` to turn them back on.
- **No login.** The UI and API have no authentication of their own; anyone who can reach port 8080 can read every cost. Keep the Service `ClusterIP` and use `kubectl port-forward`, or put kcogs behind an authenticating proxy such as oauth2-proxy.
- **More clusters.** Mount a kubeconfig and set `KCOGS_KUBECONFIG` to its path; its contexts are connected alongside the local cluster. Contexts that need an exec plugin (such as `aws eks get-token`) won't work, since the image has no such tools. Use token or client-certificate credentials. A context that doesn't answer at startup stays disconnected until kcogs restarts.
- **Cloud credentials.**

  | Cloud | How | Permissions |
  | --- | --- | --- |
  | AWS | EKS Pod Identity or IRSA (annotate the ServiceAccount) | `pricing:GetProducts`, plus `ec2:DescribeSpotPriceHistory` for Spot nodes |
  | Azure | None | None |
  | GCP | `KCOGS_GCP_API_KEY` from a Secret, as in the example | The key's project has the Cloud Billing API enabled |

## Configuration

Settings come from environment variables, or from a YAML file passed with `--config`. Environment variables override the file, and the `--in-cluster` flag overrides both.

| Variable | Config file key | Description | Default |
| --- | --- | --- | --- |
| `KCOGS_PORT` | `server.port` | HTTP port for the UI, API, and probes | `8080` |
| `KCOGS_SHUTDOWN_DELAY_SECONDS` | `server.shutdownDelaySeconds` | How long to keep serving, reporting not ready, after being told to stop | `0` |
| `KCOGS_LOG_LEVEL` | `log.level` | `debug`, `info`, `warn`, or `error` | `info` |
| `KCOGS_PRICING_REFRESH_MINUTES` | `pricing.refreshIntervalMinutes` | How long a looked-up price is kept | `60` |
| `KCOGS_GCP_API_KEY` | `pricing.gcpApiKey` | API key for GCP prices (Cloud Billing API). Prefer the variable to writing the key in a file. | (none) |
| `KCOGS_IN_CLUSTER` | `clusters.inCluster` | Read the cluster kcogs runs in. Same as `--in-cluster`. | `false` |
| `KCOGS_CLUSTER_NAME` | `clusters.inClusterName` | Name shown for that cluster | `in-cluster` |
| `KCOGS_KUBECONFIG` | `clusters.kubeconfig` | Kubeconfig read at startup; every context in it is connected | (none) |
| `KCOGS_ALLOW_CLUSTER_CHANGES` | `clusters.allowChanges` | Let the UI upload kubeconfigs and connect, disconnect, or remove clusters | `true` locally, `false` in-cluster |

Example config file:

```yaml
# kcogs --config kcogs.yaml
server:
  port: 8080
  shutdownDelaySeconds: 5
log:
  level: info
pricing:
  refreshIntervalMinutes: 60
clusters:
  inCluster: true
  inClusterName: prod-us-east-1
  kubeconfig: /etc/kcogs/kubeconfig
  allowChanges: false
```

## API

The UI is built on a JSON API at `/api/v1`. Costs are in USD per hour; multiply by 24 for a day and by 730 for a month.

| Endpoint | Returns |
| --- | --- |
| `GET /api/v1/costs` | Clusters, nodes, namespaces, and workloads in one response |
| `GET /api/v1/costs/clusters` | Clusters only |
| `GET /api/v1/costs/namespaces` | Namespaces only |
| `GET /api/v1/algorithms` | The allocation algorithms and the default |
| `GET /api/v1/clusters` | Connected clusters |
| `GET /api/v1/config` | Version, whether kcogs is in-cluster, and whether cluster changes are allowed |
| `GET /api/v1/health` | Always `healthy` while the server runs |
| `GET /healthz`, `GET /readyz` | Liveness and readiness probes (plain text) |
| `POST /api/v1/kubeconfig`, `POST /api/v1/clusters`, `DELETE /api/v1/clusters/{name}`, `DELETE /api/v1/contexts/{name}` | Cluster changes made by the UI; `403` when `KCOGS_ALLOW_CLUSTER_CHANGES` is off |

The cost endpoints take these query parameters:

| Parameter | Example | Effect |
| --- | --- | --- |
| `cluster` | `cluster=prod,staging` | Only these clusters (comma-separated). Default: every connected cluster. |
| `namespace` | `namespace=payments` | Only these namespaces' rows (comma-separated). Pods in every namespace still take part in allocation, so a namespace costs the same filtered or not. |
| `algorithm` | `algorithm=capacity-based` | `request-based` (default) or `capacity-based`. See [Allocation](#cloud-pricing). |

Examples:

```sh
# Monthly cost of each namespace in one cluster, most expensive first
curl -s 'localhost:8080/api/v1/costs/namespaces?cluster=prod' \
  | jq -r '.namespaces | sort_by(-.totalCost)[] | "\(.namespace)\t\(.totalCost * 730)"'

# Workloads in two namespaces, with idle capacity shown separately
curl -s 'localhost:8080/api/v1/costs?namespace=payments,checkout&algorithm=capacity-based' | jq '.workloads'

# Nodes without a price, and why
curl -s localhost:8080/api/v1/costs | jq '.pricingIssues'
```

An abbreviated response from `GET /api/v1/costs/namespaces?namespace=payments`:

```json
{
  "timestamp": "2026-12-15T15:20:00Z",
  "algorithm": { "id": "request-based", "name": "" },
  "totalCost": 3.1824,
  "currency": "USD",
  "namespaces": [
    { "cluster": "prod", "namespace": "payments", "totalCost": 0.4182, "podCount": 6 }
  ],
  "unpricedNodes": 1,
  "pricingIssues": [
    { "cluster": "prod", "cloud": "aws", "issue": "rate-missing", "nodeCount": 1 }
  ],
  "filters": { "namespaces": ["payments"] }
}
```

`totalCost` at the top is every priced node in the selected clusters, not just the filtered rows. Idle rows (`"isIdle": true`, named `(idle)`) appear only when no namespace filter is set, since with a filter, other namespaces' pods would look like idle capacity.

## Cloud pricing

Costs are a live run-rate estimate: each node's public list price in USD per hour, shared among the pods scheduled on it. There is no history, and no discounts (Reserved Instances, Savings Plans, committed or sustained use, negotiated rates) apply. A day is 24 hours and a month 730.

A node's cloud comes from its provider ID (`aws://`, `azure://`, `gce://`), never from its instance-type label, so a node is only ever priced on its own cloud's list. AWS credentials are loaded only when a cluster has AWS nodes, so an AKS-only setup needs no AWS credentials.

| Cloud | Nodes priced | Price source | Credentials |
| --- | --- | --- | --- |
| AWS | Linux EC2 nodes, and EKS Fargate | Price List API (`GetProducts`): the Linux, shared-tenancy, on-demand rate. Fargate's regional vCPU and GB rates at each pod's provisioned size (`CapacityProvisioned`). | The AWS SDK's default chain (`AWS_PROFILE`, SSO, environment, EKS Pod Identity, IRSA, and so on). Needs `pricing:GetProducts`, plus `ec2:DescribeSpotPriceHistory` for Spot nodes. |
| Azure | Linux AKS nodes, not virtual nodes | Retail Prices API (`prices.azure.com`): the Linux pay-as-you-go row for the VM size and region | None |
| GCP | GKE Standard Linux nodes, not Autopilot or GPU nodes | Cloud Billing Catalog: the machine type's vCPUs and memory at its series' rates | `KCOGS_GCP_API_KEY`: an API key whose project has the Cloud Billing API enabled |

**Spot nodes** are priced at Spot rates when a label marks them: `karpenter.sh/capacity-type=spot`, `eks.amazonaws.com/capacityType=SPOT`, `kubernetes.azure.com/scalesetpriority=spot`, `cloud.google.com/gke-spot=true`, `cloud.google.com/gke-preemptible=true`, or `cloud.google.com/gke-provisioning=spot`. AWS Spot uses the current price in the node's availability zone; Azure the Linux Spot row; GCP the catalog's Spot rates.

**Unpriced nodes.** A node with no price (Windows, GKE Autopilot, GPU, AKS virtual, or on-prem nodes, missing credentials, or a missing rate) is shown with a "—" and the reason, and is left out of every total rather than counted as free. Pods on it appear in no cost row. The dashboard lists what to fix, and the API reports it in `pricingIssues`.

**GCP's first load.** The Cloud Billing Catalog can't be filtered, so when `KCOGS_GCP_API_KEY` is set, kcogs reads the whole Compute Engine price list (about 45 MB) at startup and keeps it for six hours. Until it loads, GKE nodes show as loading, the dashboard checks again every 10 seconds, and `/readyz` reports not ready.

**Allocation.** A pod's share of its node is the average of its CPU and memory request fractions. Request-based allocation (`request-based`, the default) divides by the pods' total requests, so only empty nodes are idle. Capacity-based allocation (`capacity-based`) divides by the node's allocatable resources, and the remainder is shown as idle. Fargate pods pay their whole node in both. Every namespace's pods take part even when you filter by namespace, so a namespace costs the same filtered or not. A pod's workload is its controller, with ReplicaSets rolled up to their Deployment (or Argo Rollout) and Jobs to their CronJob.
