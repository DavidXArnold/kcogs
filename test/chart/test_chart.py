"""Tests for charts/kcogs: renders the chart with `helm template` and checks the result.

Run from the repo root (needs helm and PyYAML):

    python3 -m unittest discover -s test/chart -v
"""

import pathlib
import subprocess
import unittest

import yaml

CHART = pathlib.Path(__file__).resolve().parents[2] / "charts" / "kcogs"
APP_VERSION = yaml.safe_load((CHART / "Chart.yaml").read_text())["appVersion"]


def render(*sets, release="kcogs", namespace="kcogs", extra=()):
    """Render the chart and return its documents, keyed by (kind, name)."""
    args = ["helm", "template", release, str(CHART), "--namespace", namespace, *extra]
    for s in sets:
        args += ["--set", s]
    out = subprocess.run(args, check=True, capture_output=True, text=True).stdout
    docs = {}
    for doc in yaml.safe_load_all(out):
        if doc:
            docs[(doc["kind"], doc["metadata"]["name"])] = doc
    return docs


def render_error(*sets):
    args = ["helm", "template", "kcogs", str(CHART), "--namespace", "kcogs"]
    for s in sets:
        args += ["--set", s]
    result = subprocess.run(args, capture_output=True, text=True)
    return result.returncode, result.stderr


def notes(*sets):
    """Render NOTES.txt, which `helm template` leaves out."""
    args = ["helm", "install", "kcogs", str(CHART), "--namespace", "kcogs", "--dry-run=client"]
    for s in sets:
        args += ["--set", s]
    out = subprocess.run(args, check=True, capture_output=True, text=True).stdout
    return out.split("NOTES:", 1)[1]


def of_kind(docs, kind):
    return [d for (k, _), d in docs.items() if k == kind]


def deployment(docs):
    (d,) = of_kind(docs, "Deployment")
    return d


def container(docs):
    (c,) = deployment(docs)["spec"]["template"]["spec"]["containers"]
    return c


def env(docs):
    return {e["name"]: e.get("value", e.get("valueFrom")) for e in container(docs)["env"]}


class Defaults(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.docs = render()

    def test_renders_only_the_default_resources(self):
        self.assertEqual(
            sorted(self.docs),
            sorted(
                [
                    ("ServiceAccount", "kcogs"),
                    ("ClusterRole", "kcogs"),
                    ("ClusterRoleBinding", "kcogs"),
                    ("Deployment", "kcogs"),
                    ("Service", "kcogs"),
                    ("Pod", "kcogs-test"),
                ]
            ),
        )

    def test_namespaced_resources_are_in_the_release_namespace(self):
        for (kind, name), doc in self.docs.items():
            if kind not in ("ClusterRole", "ClusterRoleBinding"):
                self.assertEqual(doc["metadata"]["namespace"], "kcogs", f"{kind}/{name}")

    def test_runs_in_cluster_with_changes_off(self):
        c = container(self.docs)
        self.assertEqual(c["args"], ["--in-cluster"])
        self.assertEqual(
            env(self.docs),
            {
                "KCOGS_PORT": "8080",
                "KCOGS_LOG_LEVEL": "info",
                "KCOGS_PRICING_REFRESH_MINUTES": "60",
                "KCOGS_ALLOW_CLUSTER_CHANGES": "false",
            },
        )

    def test_image_defaults_to_the_app_version(self):
        c = container(self.docs)
        self.assertEqual(c["image"], f"ghcr.io/johnjeffers/kcogs:{APP_VERSION}")
        self.assertEqual(c["imagePullPolicy"], "IfNotPresent")

    def test_is_locked_down(self):
        pod = deployment(self.docs)["spec"]["template"]["spec"]
        self.assertEqual(pod["securityContext"], {"runAsNonRoot": True, "seccompProfile": {"type": "RuntimeDefault"}})
        self.assertEqual(
            container(self.docs)["securityContext"],
            {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True, "capabilities": {"drop": ["ALL"]}},
        )
        self.assertNotIn("volumes", pod)

    def test_probes_and_resources(self):
        c = container(self.docs)
        self.assertEqual(c["readinessProbe"]["httpGet"], {"path": "/readyz", "port": "http"})
        self.assertEqual(c["livenessProbe"]["httpGet"], {"path": "/healthz", "port": "http"})
        self.assertEqual(c["ports"], [{"name": "http", "containerPort": 8080, "protocol": "TCP"}])
        self.assertEqual(c["resources"]["requests"]["memory"], "256Mi")
        self.assertEqual(c["resources"]["limits"]["memory"], "512Mi")

    def test_service_selects_the_pods(self):
        svc = self.docs[("Service", "kcogs")]
        pod_labels = deployment(self.docs)["spec"]["template"]["metadata"]["labels"]
        self.assertEqual(svc["spec"]["type"], "ClusterIP")
        self.assertEqual(svc["spec"]["ports"], [{"name": "http", "port": 80, "targetPort": "http", "protocol": "TCP"}])
        for key, value in svc["spec"]["selector"].items():
            self.assertEqual(pod_labels[key], value)
        self.assertEqual(deployment(self.docs)["spec"]["selector"]["matchLabels"], svc["spec"]["selector"])

    def test_labels(self):
        labels = deployment(self.docs)["metadata"]["labels"]
        self.assertEqual(labels["app.kubernetes.io/name"], "kcogs")
        self.assertEqual(labels["app.kubernetes.io/instance"], "kcogs")
        self.assertEqual(labels["app.kubernetes.io/version"], APP_VERSION)
        self.assertEqual(labels["app.kubernetes.io/managed-by"], "Helm")

    def test_rbac_reads_what_kcogs_needs_and_nothing_more(self):
        role = self.docs[("ClusterRole", "kcogs")]
        rules = {(r["apiGroups"][0], tuple(r["resources"])): r["verbs"] for r in role["rules"]}
        self.assertEqual(
            rules,
            {
                ("", ("nodes", "pods", "namespaces")): ["get", "list", "watch"],
                ("apps", ("replicasets", "deployments", "statefulsets", "daemonsets")): ["get", "list", "watch"],
                ("batch", ("jobs", "cronjobs")): ["get", "list", "watch"],
                ("argoproj.io", ("rollouts",)): ["get", "list", "watch"],
            },
        )
        binding = self.docs[("ClusterRoleBinding", "kcogs")]
        self.assertEqual(binding["roleRef"]["name"], "kcogs")
        self.assertEqual(binding["subjects"], [{"kind": "ServiceAccount", "name": "kcogs", "namespace": "kcogs"}])
        self.assertEqual(deployment(self.docs)["spec"]["template"]["spec"]["serviceAccountName"], "kcogs")

    def test_helm_test_calls_readyz_through_the_service(self):
        pod = self.docs[("Pod", "kcogs-test")]
        self.assertEqual(pod["metadata"]["annotations"]["helm.sh/hook"], "test")
        self.assertEqual(pod["spec"]["containers"][0]["command"], ["wget", "-qO-", "http://kcogs:80/readyz"])
        self.assertTrue(pod["spec"]["securityContext"]["runAsNonRoot"])


class Settings(unittest.TestCase):
    def test_config_values_become_environment_variables(self):
        e = env(
            render(
                "config.clusterName=prod-us-east-1",
                "config.logLevel=debug",
                "config.pricingRefreshMinutes=15",
                "config.allowClusterChanges=true",
            )
        )
        self.assertEqual(e["KCOGS_CLUSTER_NAME"], "prod-us-east-1")
        self.assertEqual(e["KCOGS_LOG_LEVEL"], "debug")
        self.assertEqual(e["KCOGS_PRICING_REFRESH_MINUTES"], "15")
        self.assertEqual(e["KCOGS_ALLOW_CLUSTER_CHANGES"], "true")

    def test_gcp_key_comes_from_the_named_secret(self):
        e = env(render("gcp.apiKey.existingSecret=kcogs-gcp", "gcp.apiKey.key=token"))
        self.assertEqual(e["KCOGS_GCP_API_KEY"], {"secretKeyRef": {"name": "kcogs-gcp", "key": "token"}})

    def test_kubeconfig_secret_is_mounted_read_only(self):
        docs = render("kubeconfig.existingSecret=kcogs-kubeconfig", "kubeconfig.key=config")
        self.assertEqual(env(docs)["KCOGS_KUBECONFIG"], "/etc/kcogs/kubeconfig/config")
        self.assertEqual(
            container(docs)["volumeMounts"], [{"name": "kubeconfig", "mountPath": "/etc/kcogs/kubeconfig", "readOnly": True}]
        )
        self.assertEqual(
            deployment(docs)["spec"]["template"]["spec"]["volumes"],
            [{"name": "kubeconfig", "secret": {"secretName": "kcogs-kubeconfig"}}],
        )

    def test_extra_env_is_appended(self):
        e = env(render("extraEnv[0].name=HTTPS_PROXY", "extraEnv[0].value=http://proxy:3128"))
        self.assertEqual(e["HTTPS_PROXY"], "http://proxy:3128")
        self.assertEqual(e["KCOGS_ALLOW_CLUSTER_CHANGES"], "false")

    def test_image_overrides(self):
        docs = render("image.repository=registry.example.com/kcogs", "image.tag=dev", "image.pullPolicy=Never",
                      "imagePullSecrets[0].name=regcred")
        self.assertEqual(container(docs)["image"], "registry.example.com/kcogs:dev")
        self.assertEqual(container(docs)["imagePullPolicy"], "Never")
        self.assertEqual(deployment(docs)["spec"]["template"]["spec"]["imagePullSecrets"], [{"name": "regcred"}])
        self.assertEqual(deployment(docs)["metadata"]["labels"]["app.kubernetes.io/version"], "dev")

    def test_scheduling_and_pod_metadata(self):
        docs = render(
            "replicaCount=2",
            "nodeSelector.pool=system",
            "tolerations[0].key=dedicated",
            "tolerations[0].operator=Exists",
            "affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution=null",
            "podAnnotations.team=finops",
            "podLabels.tier=tools",
        )
        spec = deployment(docs)["spec"]
        self.assertEqual(spec["replicas"], 2)
        self.assertEqual(spec["template"]["spec"]["nodeSelector"], {"pool": "system"})
        self.assertEqual(spec["template"]["spec"]["tolerations"], [{"key": "dedicated", "operator": "Exists"}])
        self.assertEqual(spec["template"]["metadata"]["annotations"], {"team": "finops"})
        self.assertEqual(spec["template"]["metadata"]["labels"]["tier"], "tools")

    def test_affinity(self):
        docs = render(extra=["--set-json", 'affinity={"podAntiAffinity":{"preferredDuringSchedulingIgnoredDuringExecution":[]}}'])
        self.assertIn("podAntiAffinity", deployment(docs)["spec"]["template"]["spec"]["affinity"])

    def test_optional_blocks_can_be_turned_off(self):
        docs = render(
            "readinessProbe=null",
            "livenessProbe=null",
            "resources=null",
            "securityContext=null",
            "podSecurityContext=null",
        )
        c = container(docs)
        for key in ("readinessProbe", "livenessProbe", "resources", "securityContext"):
            self.assertNotIn(key, c)
        self.assertNotIn("securityContext", deployment(docs)["spec"]["template"]["spec"])

    def test_service_options(self):
        svc = render("service.type=NodePort", "service.port=8081", "service.annotations.a=b")[("Service", "kcogs")]
        self.assertEqual(svc["spec"]["type"], "NodePort")
        self.assertEqual(svc["spec"]["ports"][0]["port"], 8081)
        self.assertEqual(svc["metadata"]["annotations"], {"a": "b"})


class ServiceAccountAndRBAC(unittest.TestCase):
    def test_service_account_annotations(self):
        sa = render("serviceAccount.annotations.eks\\.amazonaws\\.com/role-arn=arn:aws:iam::1:role/kcogs")[
            ("ServiceAccount", "kcogs")
        ]
        self.assertEqual(sa["metadata"]["annotations"], {"eks.amazonaws.com/role-arn": "arn:aws:iam::1:role/kcogs"})

    def test_bring_your_own_service_account(self):
        docs = render("serviceAccount.create=false", "serviceAccount.name=shared")
        self.assertEqual(of_kind(docs, "ServiceAccount"), [])
        self.assertEqual(deployment(docs)["spec"]["template"]["spec"]["serviceAccountName"], "shared")
        self.assertEqual(docs[("ClusterRoleBinding", "kcogs")]["subjects"][0]["name"], "shared")

    def test_no_service_account_uses_default(self):
        docs = render("serviceAccount.create=false")
        self.assertEqual(deployment(docs)["spec"]["template"]["spec"]["serviceAccountName"], "default")

    def test_named_service_account(self):
        docs = render("serviceAccount.name=cost-reader")
        self.assertIn(("ServiceAccount", "cost-reader"), docs)

    def test_rbac_can_be_left_out(self):
        docs = render("rbac.create=false")
        self.assertEqual(of_kind(docs, "ClusterRole"), [])
        self.assertEqual(of_kind(docs, "ClusterRoleBinding"), [])

    def test_argo_rollouts_rule_can_be_left_out(self):
        role = render("rbac.argoRollouts=false")[("ClusterRole", "kcogs")]
        self.assertNotIn("argoproj.io", [r["apiGroups"][0] for r in role["rules"]])

    def test_cluster_role_name_includes_the_namespace_unless_it_repeats_the_name(self):
        docs = render(release="costs", namespace="monitoring")
        self.assertIn(("ClusterRole", "monitoring-costs-kcogs"), docs)
        binding = docs[("ClusterRoleBinding", "monitoring-costs-kcogs")]
        self.assertEqual(binding["roleRef"]["name"], "monitoring-costs-kcogs")
        self.assertEqual(binding["subjects"][0]["namespace"], "monitoring")


class Names(unittest.TestCase):
    def test_release_name_is_prefixed_unless_it_contains_the_chart_name(self):
        self.assertIn(("Deployment", "prod-kcogs"), render(release="prod"))
        self.assertIn(("Deployment", "kcogs-prod"), render(release="kcogs-prod"))

    def test_overrides(self):
        self.assertIn(("Deployment", "cost"), render("fullnameOverride=cost"))
        docs = render("nameOverride=cogs", release="prod")
        self.assertIn(("Deployment", "prod-cogs"), docs)
        self.assertEqual(deployment(docs)["metadata"]["labels"]["app.kubernetes.io/name"], "cogs")

    def test_long_names_are_truncated(self):
        name = "x" * 53  # the longest release name helm allows
        for (kind, n) in render(release=name):
            self.assertLessEqual(len(n), 63, kind)


class Exposure(unittest.TestCase):
    def test_ingress(self):
        docs = render(
            "ingress.enabled=true",
            "ingress.className=nginx",
            "ingress.annotations.a=b",
            "ingress.tls[0].secretName=kcogs-tls",
            "ingress.tls[0].hosts[0]=kcogs.example.com",
        )
        ing = docs[("Ingress", "kcogs")]
        self.assertEqual(ing["spec"]["ingressClassName"], "nginx")
        self.assertEqual(ing["metadata"]["annotations"], {"a": "b"})
        self.assertEqual(ing["spec"]["tls"], [{"secretName": "kcogs-tls", "hosts": ["kcogs.example.com"]}])
        (rule,) = ing["spec"]["rules"]
        self.assertEqual(rule["host"], "kcogs.example.com")
        self.assertEqual(
            rule["http"]["paths"],
            [{"path": "/", "pathType": "Prefix", "backend": {"service": {"name": "kcogs", "port": {"name": "http"}}}}],
        )

    def test_ingress_without_a_class(self):
        ing = render("ingress.enabled=true")[("Ingress", "kcogs")]
        self.assertNotIn("ingressClassName", ing["spec"])
        self.assertNotIn("tls", ing["spec"])

    def test_http_route(self):
        docs = render(
            "httpRoute.enabled=true",
            "httpRoute.parentRefs[0].name=gateway",
            "httpRoute.parentRefs[0].namespace=gateway-system",
            "httpRoute.hostnames[0]=kcogs.example.com",
            "httpRoute.annotations.a=b",
            "service.port=8081",
        )
        route = docs[("HTTPRoute", "kcogs")]
        self.assertEqual(route["spec"]["parentRefs"], [{"name": "gateway", "namespace": "gateway-system"}])
        self.assertEqual(route["spec"]["hostnames"], ["kcogs.example.com"])
        self.assertEqual(route["spec"]["rules"], [{"backendRefs": [{"name": "kcogs", "port": 8081}]}])
        self.assertEqual(route["metadata"]["annotations"], {"a": "b"})

    def test_http_route_needs_a_gateway(self):
        code, stderr = render_error("httpRoute.enabled=true")
        self.assertNotEqual(code, 0)
        self.assertIn("httpRoute.parentRefs must name at least one Gateway", stderr)


class Notes(unittest.TestCase):
    def test_default_notes(self):
        text = notes()
        self.assertIn("kubectl -n kcogs port-forward svc/kcogs 8080:80", text)
        self.assertIn("curl -s localhost:8080/api/v1/costs/namespaces", text)
        self.assertIn("GKE nodes stay unpriced", text)
        self.assertNotIn("authenticating proxy", text)

    def test_notes_name_the_cluster_and_warn_when_exposed(self):
        text = notes(
            "config.clusterName=prod",
            "gcp.apiKey.existingSecret=kcogs-gcp",
            "ingress.enabled=true",
            "httpRoute.enabled=true",
            "httpRoute.parentRefs[0].name=gateway",
            "httpRoute.hostnames[0]=kcogs.example.com",
        )
        self.assertIn('as "prod"', text)
        self.assertIn("Ingress hosts: kcogs.example.com", text)
        self.assertIn("HTTPRoute hostnames: kcogs.example.com", text)
        self.assertIn("authenticating proxy", text)
        self.assertNotIn("GKE nodes stay unpriced", text)


class PlainManifest(unittest.TestCase):
    def test_deploy_manifest_matches_the_chart(self):
        manifest = (CHART.parents[1] / "deploy" / "kcogs.yaml").read_text()
        docs = [d for d in yaml.safe_load_all(manifest) if d]
        self.assertEqual(docs[0], {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": "kcogs"}})
        rendered = render(extra=["--skip-tests"])
        self.assertEqual({(d["kind"], d["metadata"]["name"]): d for d in docs[1:]}, rendered)


if __name__ == "__main__":
    unittest.main()
