#!/usr/bin/env bash
# End-to-end test of the cost.kcogs.io aggregated API: installs the chart in
# the current kube context, checks kubectl and RBAC against it, and uninstalls.
#
#   test/e2e/aggregated-api.sh <image repository> <image tag> [extra helm args...]
#
# Needs cluster-admin. Uses the namespaces kcogs-e2e and kcogs-e2e-team, which
# it deletes afterwards. Nodes without a cloud provider (kind, k3s) show as
# unpriced, so lists can be empty; the test checks access, not amounts.
set -euo pipefail

repo=${1:?image repository}
tag=${2:?image tag}
shift 2

release=kcogs-e2e
ns=kcogs-e2e
team=kcogs-e2e-team
failures=0

pass() { printf '  ok   %s\n' "$1"; }
fail() { printf '  FAIL %s\n' "$1"; failures=$((failures + 1)); }

# expect <description> <grep pattern> <command...>: the command's output
# (stdout and stderr) must match the pattern
expect() {
  local description=$1 pattern=$2
  shift 2
  local out
  out=$("$@" 2>&1 || true)
  if grep -Eq -- "$pattern" <<<"$out"; then
    pass "$description"
  else
    fail "$description"
    printf '       wanted /%s/, got:\n%s\n' "$pattern" "$(sed 's/^/       /' <<<"$out")"
  fi
}

cleanup() {
  helm uninstall "$release" -n "$ns" --wait >/dev/null 2>&1 || true
  kubectl delete namespace "$ns" "$team" --wait=false >/dev/null 2>&1 || true
}
trap cleanup EXIT

echo "Installing $repo:$tag with the aggregated API"
helm install "$release" "$(dirname "$0")/../../charts/kcogs" -n "$ns" --create-namespace \
  --set image.repository="$repo" --set image.tag="$tag" --set image.pullPolicy=IfNotPresent \
  --set config.clusterName=e2e --set aggregatedApi.enabled=true \
  --wait --timeout 3m "$@"
kubectl wait --for=condition=Available apiservice/v1alpha1.cost.kcogs.io --timeout=120s

echo "Discovery and reads"
expect "api-resources lists the four resources" 'clustercosts.*namespacecosts|namespacecosts.*nodecosts' \
  sh -c 'kubectl api-resources --api-group=cost.kcogs.io --no-headers | sort | tr "\n" " "'
expect "kubectl get shows the Table columns" '^NAME +HOURLY +MONTHLY +IDLE +NODES +UNPRICED +PODS' kubectl get clustercosts
expect "the cluster is named from config.clusterName" '^e2e ' kubectl get clustercosts --no-headers
expect "-o wide adds priority columns" 'ALGORITHM' kubectl get clustercosts -o wide
expect "get by name returns the object" 'kind: ClusterCost' kubectl get clustercost e2e -o yaml
expect "every node is listed" "^$(kubectl get nodes --no-headers | wc -l | tr -d ' ')$" \
  sh -c 'kubectl get nodecosts --no-headers | wc -l | tr -d " "'
expect "namespaced resources list across namespaces" '^(NAMESPACE|No resources found)' kubectl get namespacecosts -A
expect "the kcogs category finds them all" 'clustercost.cost.kcogs.io/e2e' kubectl get kcogs -A
expect "an unknown name is NotFound" 'NotFound.*clustercosts.cost.kcogs.io "missing" not found' kubectl get clustercost missing
expect "writes are refused" 'MethodNotAllowed.*read-only' kubectl delete clustercost e2e
expect "watch is refused" 'MethodNotAllowed.*watch is not supported' timeout 10 kubectl get clustercosts --watch

echo "RBAC"
kubectl create namespace "$team" >/dev/null
kubectl -n "$team" create rolebinding e2e-view --clusterrole=view --user=e2e-alice >/dev/null
expect "view in a namespace grants its costs" '^yes' kubectl auth can-i list workloadcosts.cost.kcogs.io -n "$team" --as e2e-alice
expect "a namespace viewer reads that namespace" '^(NAME|No resources found)' kubectl get namespacecosts,workloadcosts -n "$team" --as e2e-alice
expect "and not another namespace" 'Forbidden.*cannot list resource "workloadcosts".*namespace "default"' kubectl get workloadcosts -n default --as e2e-alice
expect "nor every namespace" 'Forbidden.*at the cluster scope' kubectl get namespacecosts -A --as e2e-alice
expect "nor cluster-wide costs" 'Forbidden.*clustercosts' kubectl get clustercosts --as e2e-alice
expect "a user with no grants reads nothing" 'Forbidden' kubectl get namespacecosts -n "$team" --as e2e-bob

echo "Upgrade and uninstall"
ca_before=$(kubectl get apiservice v1alpha1.cost.kcogs.io -o jsonpath='{.spec.caBundle}')
# Query the API throughout the upgrade: the pod being replaced must keep
# answering until the new one takes over
probe_log=$(mktemp)
(
  while [[ ! -e "$probe_log.stop" ]]; do
    kubectl get clustercosts --no-headers >/dev/null 2>>"$probe_log" && echo ok >>"$probe_log.ok"
    sleep 0.2
  done
) &
prober=$!
helm upgrade "$release" "$(dirname "$0")/../../charts/kcogs" -n "$ns" --reuse-values --set config.logLevel=debug --wait --timeout 3m >/dev/null
# The old pod drains for config.shutdownDelaySeconds after the new one is ready
sleep 8
touch "$probe_log.stop"
wait "$prober"
answered=$(wc -l <"$probe_log.ok" 2>/dev/null | tr -d ' ')
if [[ -s "$probe_log" ]]; then
  fail "the API answers throughout the upgrade ($answered answered, these failed:)"
  sed 's/^/       /' "$probe_log" | sort | uniq -c | head -5
else
  pass "the API answers throughout the upgrade ($answered requests)"
fi
rm -f "$probe_log" "$probe_log.stop" "$probe_log.ok"
ca_after=$(kubectl get apiservice v1alpha1.cost.kcogs.io -o jsonpath='{.spec.caBundle}')
if [[ -n "$ca_before" && "$ca_before" == "$ca_after" ]]; then pass "the CA survives an upgrade"; else fail "the CA survives an upgrade"; fi
kubectl wait --for=condition=Available apiservice/v1alpha1.cost.kcogs.io --timeout=120s >/dev/null
expect "the API still answers after the upgrade" '^e2e ' kubectl get clustercosts --no-headers
expect "helm test passes" 'Phase: +Succeeded' helm test "$release" -n "$ns"
helm uninstall "$release" -n "$ns" --wait >/dev/null
expect "uninstall removes the APIService" 'NotFound' kubectl get apiservice v1alpha1.cost.kcogs.io

if ((failures > 0)); then
  echo "$failures check(s) failed"
  exit 1
fi
echo "All checks passed"
