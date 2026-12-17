# kcogs

Get visibility into Cost of Goods Sold in Kubernetes clusters.

It prices nodes on AWS (EKS, including Fargate), Azure (AKS), and GCP (GKE Standard only, not Autopilot), splits each node's cost among the pods on it, and shows the result by cluster, node, namespace, and workload in a web UI and a JSON API.

![kCOGS Screenshot](images/kcogs.png)

You can run kcogs two ways:

- **[Locally](#running-locally)**, reading clusters from your own kubeconfigs. Good for a quick look across many clusters.
- **[In a cluster](#running-in-a-cluster)**, as a Deployment that prices the cluster it runs in. Good for a shared, always-on view.

Both serve the same UI and [API](#api) from one binary. In a cluster, kcogs can also [answer `kubectl`](#query-costs-with-kubectl): `kubectl get namespacecosts -A`, with the cluster's own RBAC deciding who sees what.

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
make e2e E2E_IMAGE=kcogs E2E_TAG=dev            # the kubectl API end to end in the current kube context (needs cluster-admin)
```

The chart tests need the [helm-unittest](https://github.com/helm-unittest/helm-unittest) plugin: `helm plugin install https://github.com/helm-unittest/helm-unittest`.

After changing the Helm chart, regenerate the plain manifest with `make manifests` and commit `deploy/kcogs.yaml`; CI fails if it's out of date. CI also installs the chart on a kind cluster once for each values file in `charts/kcogs/ci/` and runs `helm test`, and runs `test/e2e/aggregated-api.sh` on kind with the chart's own CA and with cert-manager.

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

aggregatedApi:
  enabled: true                      # answer kubectl; see "Query costs with kubectl" below

ingress:                             # only behind an authenticating proxy: kcogs has no login
  enabled: true
  className: nginx
  hosts:
    - host: kcogs.example.com
      paths: [{ path: /, pathType: Prefix }]
```

Check an install with `helm test kcogs -n kcogs`, which calls `/readyz` through the Service.

### Install without Helm

[deploy/kcogs.yaml](deploy/kcogs.yaml) is the chart rendered with its defaults into the `kcogs` namespace: Namespace, ServiceAccount, ClusterRole and binding, Deployment, and Service. It leaves the [kubectl API](#query-costs-with-kubectl) off; for that, render the chart yourself with `helm template kcogs charts/kcogs -n kcogs --set aggregatedApi.enabled=true`.

```sh
kubectl apply -f deploy/kcogs.yaml
kubectl -n kcogs rollout status deploy/kcogs
```

It uses the image `ghcr.io/johnjeffers/kcogs` at the chart's version. To use your own, edit the Deployment's `image`, or build one with `make image` (`make image CONTAINER_TOOL=nerdctl IMAGE=registry.example.com/kcogs:dev` for other tools and names). The image is built `FROM scratch`: only the static binary and a CA bundle for the cloud price APIs, no shell. It is about 60 MB and runs as user 65532. With no shell to `kubectl exec` into, debug a pod with `kubectl debug -it <pod> --image=busybox --target=kcogs`.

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
- **No login.** The UI and the `/api/v1` API have no authentication of their own; anyone who can reach the Service's HTTP port can read every cost. (The [kubectl API](#query-costs-with-kubectl) is different: kube-apiserver checks who is asking.) Keep it `ClusterIP` and use `kubectl port-forward`, or put kcogs behind an authenticating proxy such as oauth2-proxy before enabling the Ingress or HTTPRoute.
- **More clusters.** Put a kubeconfig in a Secret and set `kubeconfig.existingSecret` (the chart mounts it and sets `KCOGS_KUBECONFIG`); its contexts are connected alongside the local cluster. Contexts that need an exec plugin (such as `aws eks get-token`) won't work, since the image has no such tools. Use token or client-certificate credentials. A context that doesn't answer at startup stays disconnected until kcogs restarts.
- **Cloud credentials.**

  | Cloud | How | Permissions |
  | --- | --- | --- |
  | AWS | EKS Pod Identity (associate a role with the ServiceAccount) or IRSA (`serviceAccount.annotations`) | `pricing:GetProducts`, plus `ec2:DescribeSpotPriceHistory` for Spot nodes |
  | Azure | None | None |
  | GCP | An API key in a Secret, named by `gcp.apiKey.existingSecret` (sets `KCOGS_GCP_API_KEY`) | The key's project has the Cloud Billing API enabled |

### Query costs with kubectl

kcogs can also serve its costs as a Kubernetes API, `cost.kcogs.io/v1alpha1`, registered with kube-apiserver as an [aggregated API](https://kubernetes.io/docs/concepts/extend-kubernetes/api-extension/apiserver-aggregation/). `kubectl` and any Kubernetes client can then read costs with the cluster's own login, and RBAC decides who sees what.

Turn it on with Helm:

```sh
helm upgrade --install kcogs oci://ghcr.io/<owner>/charts/kcogs -n kcogs --create-namespace \
  --set config.clusterName=prod-us-east-1 --set aggregatedApi.enabled=true
kubectl wait --for=condition=Available apiservice/v1alpha1.cost.kcogs.io
```

Installing it needs cluster-admin. It registers the `v1alpha1.cost.kcogs.io` APIService (so only one kcogs per cluster can serve it), binds `system:auth-delegator`, and binds the `extension-apiserver-authentication-reader` Role in `kube-system`. kube-apiserver reaches kcogs over TLS on the Service's port 443. By default the chart makes its own CA and keeps it across upgrades. To have cert-manager issue the certificate instead:

```yaml
aggregatedApi:
  enabled: true
  certManager:
    enabled: true
    issuerRef: { name: corp-ca, kind: ClusterIssuer }   # leave out for a self-signed Issuer
```

Then:

```console
$ kubectl get clustercosts
NAME             HOURLY   MONTHLY   IDLE     NODES   UNPRICED   PODS
prod-us-east-1   1.0500   766.50    0.2500   3       1          5

$ kubectl get namespacecosts -A
NAMESPACE   NAME       HOURLY   MONTHLY   PODS
batch       batch      0.0500   36.50     1
payments    payments   0.6000   438.00    3

$ kubectl get workloadcosts -n payments
NAME                  KIND         HOURLY   MONTHLY   PODS
checkout.deployment   Deployment   0.4000   292.00    2
checkout.pod          Pod          0.2000   146.00    1

$ kubectl get nodecosts -o wide
NAME     INSTANCE-TYPE     CAPACITY    HOURLY   MONTHLY   PODS   ZONE         ISSUE
node-a   m5.large          on-demand   1.0000   730.00    3      us-east-1a
node-b   Standard_D4s_v5               -        -         1                   unsupported
```

`kubectl get kcogs -A` lists all four kinds. `-o yaml` shows each object in full:

```console
$ kubectl get workloadcost checkout.deployment -n payments -o yaml
apiVersion: cost.kcogs.io/v1alpha1
kind: WorkloadCost
metadata:
  name: checkout.deployment
  namespace: payments
spec:
  kind: Deployment
  name: checkout
status:
  algorithm: request-based
  currency: USD
  hourlyCost: "0.4000"
  monthlyCost: "292.00"
  observedAt: "2026-12-15T15:20:00Z"
  pods: 2
  pricedBy: list
```

| Resource | Scope | One object per | Name |
| --- | --- | --- | --- |
| `clustercosts` | Cluster | the cluster kcogs runs in | `config.clusterName` |
| `namespacecosts` | Namespaced | namespace with priced pods, in that namespace | the namespace |
| `workloadcosts` | Namespaced | Deployment, StatefulSet, DaemonSet, CronJob, Rollout, or bare Pod | the workload's; `<name>.<kind>` when two kinds share a name |
| `nodecosts` | Cluster | node | the node's |

Costs are computed when you ask, the same way as in the UI: every namespace's pods take part, so a namespace or workload costs the same however you query it. An unpriced node shows `-`, and its pods are in no cost. The API reports only the cluster kcogs runs in, even when it also reads other clusters through `kubeconfig.existingSecret`, and it uses the default allocation algorithm (`request-based`). It is read-only: `watch` and every write are refused. Objects have no labels, and field selectors work on `metadata.name` and `metadata.namespace`.

**Who can see what.** The chart's viewer ClusterRole (`kcogs-viewer` for a release named `kcogs` in the `kcogs` namespace; `kubectl get clusterrole -l app.kubernetes.io/instance=<release>` finds it for others) grants `get` and `list` on `cost.kcogs.io`, and is added to the built-in `view` role. So anyone who can view a namespace can see its `namespacecosts` and `workloadcosts`, and nothing else. `clustercosts` and `nodecosts` are cluster-wide, so they need a ClusterRoleBinding:

```sh
# Let the finops group see every cost
kubectl create clusterrolebinding finops-costs --clusterrole=kcogs-viewer --group=finops
kubectl auth can-i list nodecosts.cost.kcogs.io --as=jane --as-group=finops   # yes
```

Set `aggregatedApi.viewerRole.aggregateToView=false` to grant cost access only through your own bindings.

**If `kubectl get` fails.** `kubectl get apiservice v1alpha1.cost.kcogs.io` shows whether kube-apiserver can reach kcogs, and `kubectl describe` on it says why not (for example, the pod isn't ready or the CA doesn't match). kcogs logs `serving the aggregated API` once it is listening, and exits with a message if it can't read `kube-system/extension-apiserver-authentication` or its certificate.

## Configuration

Settings come from environment variables, or from a YAML file passed with `--config`. Environment variables override the file, and command-line flags (`--in-cluster`, `--aggregated-api`, `--secure-port`, `--tls-cert-file`, `--tls-private-key-file`) override both. The Helm chart sets the environment variables from its values.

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
| `KCOGS_AGGREGATED_API` | `aggregatedApi.enabled` | `aggregatedApi.enabled` | Serve the [kubectl API](#query-costs-with-kubectl). Needs in-cluster mode and a certificate. Same as `--aggregated-api`. | `false` |
| `KCOGS_SECURE_PORT` | `aggregatedApi.securePort` | `aggregatedApi.securePort` | HTTPS port for that API. Same as `--secure-port`. | `8443` |
| `KCOGS_TLS_CERT_FILE`, `KCOGS_TLS_KEY_FILE` | `aggregatedApi.tlsCertFile`, `aggregatedApi.tlsKeyFile` | (set by the chart) | Its serving certificate and key, read again when they change. Same as `--tls-cert-file` and `--tls-private-key-file`. | (none) |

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
aggregatedApi:
  enabled: true
  securePort: 8443
  tlsCertFile: /etc/kcogs/tls/tls.crt
  tlsKeyFile: /etc/kcogs/tls/tls.key
```

## API

The UI is built on a JSON API at `/api/v1`, served on the HTTP port. (For the Kubernetes-style API that `kubectl` uses, see [Query costs with kubectl](#query-costs-with-kubectl).) Costs are in USD per hour; multiply by 24 for a day and by 730 for a month.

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
