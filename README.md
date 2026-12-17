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
make chart-lint                                 # helm lint, with defaults and with every option on
make chart-test                                 # chart template tests in charts/kcogs/tests (needs helm-unittest)
```

The chart tests need the [helm-unittest](https://github.com/helm-unittest/helm-unittest) plugin: `helm plugin install https://github.com/helm-unittest/helm-unittest`.

After changing the Helm chart, regenerate the plain manifest with `make manifests` and commit `deploy/kcogs.yaml`; CI fails if it's out of date. CI also installs the chart on a kind cluster once for each values file in `charts/kcogs/ci/` and runs `helm test`.

## Running in a cluster

kcogs runs as a Deployment, reads the cluster it runs in with its service account (`--in-cluster`), and serves the UI and API through a `ClusterIP` Service.

### Install with Helm

Tagged releases (`v*`) publish the chart to `oci://ghcr.io/<owner>/charts/kcogs` and multi-arch images (`linux/amd64`, `linux/arm64`) to `ghcr.io/<owner>/kcogs`:

```sh
helm install kcogs oci://ghcr.io/<owner>/charts/kcogs --namespace kcogs --create-namespace
kubectl -n kcogs rollout status deploy/kcogs
```

Or install from a checkout, with an image you built and pushed:

```sh
helm install kcogs ./charts/kcogs --namespace kcogs --create-namespace \
  --set image.repository=registry.example.com/kcogs --set image.tag=dev
```

Common settings, as a values file (`helm install ... -f values.yaml`). Every setting is described in [charts/kcogs/values.yaml](charts/kcogs/values.yaml).

```yaml
config:
  clusterName: prod-us-east-1        # shown in the UI and API; default "in-cluster"

serviceAccount:
  annotations:                       # AWS prices with IRSA (EKS Pod Identity needs no annotation)
    eks.amazonaws.com/role-arn: arn:aws:iam::123456789012:role/kcogs

gcp:
  apiKey:
    existingSecret: kcogs-gcp        # GKE prices: kubectl -n kcogs create secret generic kcogs-gcp --from-literal=apiKey=...

kubeconfig:
  existingSecret: kcogs-kubeconfig   # also price other clusters: kubectl -n kcogs create secret generic kcogs-kubeconfig --from-file=kubeconfig=./kubeconfig

rbac:
  argoRollouts: false                # leave out the Argo Rollouts rule if you don't use them

ingress:                             # only behind an authenticating proxy: kcogs has no login
  enabled: true
  className: nginx
  hosts:
    - host: kcogs.example.com
      paths: [{ path: /, pathType: Prefix }]
```

Check an install with `helm test kcogs -n kcogs`, which calls `/readyz` through the Service.

### Install without Helm

[deploy/kcogs.yaml](deploy/kcogs.yaml) is the chart rendered with its defaults into the `kcogs` namespace: Namespace, ServiceAccount, ClusterRole and binding, Deployment, and Service.

```sh
kubectl apply -f deploy/kcogs.yaml
kubectl -n kcogs rollout status deploy/kcogs
```

It uses the image `ghcr.io/johnjeffers/kcogs` at the chart's version. To use your own, edit the Deployment's `image`, or build one with `make image` (`make image CONTAINER_TOOL=nerdctl IMAGE=registry.example.com/kcogs:dev` for other tools and names). The image is built `FROM scratch`: only the static binary and a CA bundle for the cloud price APIs, no shell. It is about 31 MB and runs as user 65532. With no shell to `kubectl exec` into, debug a pod with `kubectl debug -it <pod> --image=busybox --target=kcogs`.

### Open the UI and query the API

```sh
kubectl -n kcogs port-forward svc/kcogs 8080:80
```

Then open <http://localhost:8080>, or call the [API](#api):

```sh
curl -s localhost:8080/api/v1/costs/namespaces | jq '.namespaces[] | {namespace, totalCost}'
```

Other pods can reach it at `http://kcogs.kcogs.svc` (port 80).

### How in-cluster mode behaves

- **Probes.** `/healthz` answers while the process is up. `/readyz` waits for two things: the GCP price list to load (only when a GCP API key is set, and at most two minutes), and the cluster kcogs runs in to answer. Other connected clusters don't affect readiness.
- **Rolling updates.** Kubernetes can still send a pod requests for a moment after telling it to stop. kcogs keeps serving for `config.shutdownDelaySeconds` (5 by default in the chart), answering `/readyz` with `shutting down`, before it closes its port. `terminationGracePeriodSeconds` (40) leaves room for that plus 30 seconds for requests in flight; raise it if you raise the delay.
- **No cluster changes from the UI.** Kubeconfig uploads and connecting, disconnecting, or removing clusters are off (the API answers `403`), since anyone who can reach the UI could otherwise make kcogs use their credentials. The UI shows the connected clusters read-only. Set `config.allowClusterChanges=true` (`KCOGS_ALLOW_CLUSTER_CHANGES=true`) to turn them back on.
- **No login.** The UI and API have no authentication of their own; anyone who can reach the Service can read every cost. Keep it `ClusterIP` and use `kubectl port-forward`, or put kcogs behind an authenticating proxy such as oauth2-proxy before enabling the Ingress or HTTPRoute.
- **More clusters.** Put a kubeconfig in a Secret and set `kubeconfig.existingSecret` (the chart mounts it and sets `KCOGS_KUBECONFIG`); its contexts are connected alongside the local cluster. Contexts that need an exec plugin (such as `aws eks get-token`) won't work, since the image has no such tools. Use token or client-certificate credentials. A context that doesn't answer at startup stays disconnected until kcogs restarts.
- **Cloud credentials.**

  | Cloud | How | Permissions |
  | --- | --- | --- |
  | AWS | EKS Pod Identity (associate a role with the ServiceAccount) or IRSA (`serviceAccount.annotations`) | `pricing:GetProducts`, plus `ec2:DescribeSpotPriceHistory` for Spot nodes |
  | Azure | None | None |
  | GCP | An API key in a Secret, named by `gcp.apiKey.existingSecret` (sets `KCOGS_GCP_API_KEY`) | The key's project has the Cloud Billing API enabled |

## Configuration

Settings come from environment variables, or from a YAML file passed with `--config`. Environment variables override the file, and the `--in-cluster` flag overrides both. The Helm chart sets the environment variables from its values.

| Variable | Config file key | Helm value | Description | Default |
| --- | --- | --- | --- | --- |
| `KCOGS_PORT` | `server.port` | (container port fixed at 8080; set `service.port` for the Service) | HTTP port for the UI, API, and probes | `8080` |
| `KCOGS_SHUTDOWN_DELAY_SECONDS` | `server.shutdownDelaySeconds` | `config.shutdownDelaySeconds` | How long to keep serving, reporting not ready, after being told to stop | `0` (`5` in the chart) |
| `KCOGS_LOG_LEVEL` | `log.level` | `config.logLevel` | `debug`, `info`, `warn`, or `error` | `info` |
| `KCOGS_PRICING_REFRESH_MINUTES` | `pricing.refreshIntervalMinutes` | `config.pricingRefreshMinutes` | How long a looked-up price is kept | `60` |
| `KCOGS_GCP_API_KEY` | `pricing.gcpApiKey` | `gcp.apiKey.existingSecret` | API key for GCP prices (Cloud Billing API). Prefer the variable to writing the key in a file. | (none) |
| `KCOGS_IN_CLUSTER` | `clusters.inCluster` | (always on) | Read the cluster kcogs runs in. Same as `--in-cluster`. | `false` |
| `KCOGS_CLUSTER_NAME` | `clusters.inClusterName` | `config.clusterName` | Name shown for that cluster | `in-cluster` |
| `KCOGS_KUBECONFIG` | `clusters.kubeconfig` | `kubeconfig.existingSecret` | Kubeconfig read at startup; every context in it is connected | (none) |
| `KCOGS_ALLOW_CLUSTER_CHANGES` | `clusters.allowChanges` | `config.allowClusterChanges` | Let the UI upload kubeconfigs and connect, disconnect, or remove clusters | `true` locally, `false` in-cluster |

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
