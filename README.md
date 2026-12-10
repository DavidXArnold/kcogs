# kcogs

Get visibility into Cost of Goods Sold in Kubernetes clusters.

It prices nodes on AWS (EKS, including Fargate), Azure (AKS), and GCP (GKE Standard only, not Autopilot).

![kCOGS Screenshot](images/kcogs.png)

## Localdev

Currently, the only way to use the app is to clone this repo and run it locally.

### Prerequisites

- Go and Node (versions in `mise.toml`)
- Valid kubeconfig file(s)
- Credentials for the clouds your clusters run on (see [Cloud pricing](#cloud-pricing))

### Running the App

Install dependencies:

```sh
make install
```

Build the app:

```sh
make build
```

Set credentials for the clouds you use (see [Cloud pricing](#cloud-pricing)), for example:

```sh
export AWS_PROFILE=profile_name
export KCOGS_GCP_API_KEY=your_api_key
```

Start the app:

```sh
./backend/bin/kcogs
```

Open http://localhost:8080

### Development

Start the app in dev mode for hot code reloading during development:

```sh
make dev
```

Open http://localhost:3000

### Environment Variables

| Variable                        | Description                                   | Default     |
| ------------------------------- | --------------------------------------------- | ----------- |
| `KCOGS_PORT`                    | HTTP server port                              | `8080`      |
| `KCOGS_LOG_LEVEL`               | Log level (`debug`, `info`, `warn`, `error`)  | `info`      |
| `KCOGS_PRICING_REFRESH_MINUTES` | How long a looked-up price is kept            | `60`        |
| `KCOGS_GCP_API_KEY`             | API key for GCP prices (Cloud Billing API)    | (none)      |

## Cloud pricing

Costs are a live run-rate estimate: each node's public list price in USD per hour, shared among the pods scheduled on it. There is no history, and no discounts (Reserved Instances, Savings Plans, committed or sustained use, negotiated rates) apply. A day is 24 hours and a month 730.

A node's cloud comes from its provider ID (`aws://`, `azure://`, `gce://`), never from its instance-type label, so a node is only ever priced on its own cloud's list. Each cloud's credentials are loaded only when a cluster has nodes on it, so an AKS-only setup needs no AWS credentials.

| Cloud | Nodes priced | Price source | Credentials |
| --- | --- | --- | --- |
| AWS | Linux EC2 nodes, and EKS Fargate | Price List API (`GetProducts`): the Linux, shared-tenancy, on-demand rate. Fargate's regional vCPU and GB rates at each pod's provisioned size (`CapacityProvisioned`). | The AWS SDK's default chain (`AWS_PROFILE`, SSO, environment, and so on). Needs `pricing:GetProducts`, plus `ec2:DescribeSpotPriceHistory` for Spot nodes. |
| Azure | Linux AKS nodes, not virtual nodes | Retail Prices API (`prices.azure.com`): the Linux pay-as-you-go row for the VM size and region | None |
| GCP | GKE Standard Linux nodes, not Autopilot or GPU nodes | Cloud Billing Catalog: the machine type's vCPUs and memory at its series' rates | `KCOGS_GCP_API_KEY`: an API key whose project has the Cloud Billing API enabled |

**Spot nodes** are priced at Spot rates when a label marks them: `karpenter.sh/capacity-type=spot`, `eks.amazonaws.com/capacityType=SPOT`, `kubernetes.azure.com/scalesetpriority=spot`, `cloud.google.com/gke-spot=true`, `cloud.google.com/gke-preemptible=true`, or `cloud.google.com/gke-provisioning=spot`. AWS Spot uses the current price in the node's availability zone; Azure the Linux Spot row; GCP the catalog's Spot rates.

**Unpriced nodes.** A node with no price (Windows, GKE Autopilot, GPU, AKS virtual, or on-prem nodes, missing credentials, or a missing rate) is shown with a "—" and the reason, and is left out of every total rather than counted as free. Pods on it appear in no cost row. The dashboard lists what to fix.

**GCP's first load.** The Cloud Billing Catalog can't be filtered, so kcogs reads the whole Compute Engine price list (about 45 MB) at startup and keeps it for six hours. Until it loads, GKE nodes show as loading and the dashboard checks again every 10 seconds.

**Allocation.** A pod's share of its node is the average of its CPU and memory request fractions. Request-based allocation divides by the pods' total requests, so only empty nodes are idle. Capacity-based allocation divides by the node's allocatable resources, and the remainder is shown as idle. Fargate pods pay their whole node in both. Every namespace's pods take part even when you filter by namespace, so a namespace costs the same filtered or not. A pod's workload is its controller, with ReplicaSets rolled up to their Deployment (or Argo Rollout) and Jobs to their CronJob.
