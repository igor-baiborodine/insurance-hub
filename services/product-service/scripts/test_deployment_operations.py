#!/usr/bin/env python3
"""Pure deployment guard tests; no shared Kubernetes target is contacted."""

from __future__ import annotations

import os
import signal
import subprocess
import sys
import unittest
from contextlib import nullcontext
from copy import deepcopy
from pathlib import Path
from unittest.mock import call, patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import deployment_lifecycle  # noqa: E402
import product_deployment_checks as deployment  # noqa: E402


class DeploymentGuardTests(unittest.TestCase):
    def test_cli_signal_boundaries_preserve_status_and_unwind(self) -> None:
        for owner in (deployment, deployment_lifecycle):
            for requested_signal, expected_status in (
                (signal.SIGINT, 130),
                (signal.SIGTERM, 143),
            ):
                cleaned = False

                def interrupted(_argv=None, selected_signal=requested_signal):
                    nonlocal cleaned
                    try:
                        os.kill(os.getpid(), selected_signal)
                    finally:
                        cleaned = True
                    return 0

                with patch.object(owner, "main", interrupted):
                    self.assertEqual(owner.cli([]), expected_status)
                self.assertTrue(cleaned)

    def test_probe_comparison_accepts_only_the_known_server_default(self) -> None:
        declared = {"httpGet": {"path": "/livez", "port": "management"}, "failureThreshold": 30}
        self.assertTrue(deployment.matching_probe(declared, declared))
        self.assertTrue(deployment.matching_probe({**declared, "successThreshold": 1}, declared))
        self.assertFalse(deployment.matching_probe({**declared, "successThreshold": 2}, declared))
        self.assertFalse(deployment.matching_probe({**declared, "periodSeconds": 3}, declared))

    def test_stopped_endpoint_slice_may_have_null_endpoints(self) -> None:
        endpoints = {"items": [{"endpoints": None}]}
        self.assertFalse(
            any(
                endpoint.get("conditions", {}).get("ready") is True
                for item in endpoints["items"]
                for endpoint in (item.get("endpoints") or [])
            )
        )

    def test_rendered_local_inventory_injects_source_identity(self) -> None:
        values = {
            "DEPLOY_ENV": "local-dev",
            "DEPLOY_CONTEXT": "kind-local-dev-insurance-hub",
            "DEPLOY_SVC_NS": "local-dev-all",
            "DEPLOY_DATA_NS": "local-dev-all",
            "DEPLOY_IMAGE_REF": "insurance-hub-product-api:1.0.0-local.4c1470549413",
        }
        with patch.dict(os.environ, values):
            target = deployment.Target()
            with patch.object(target, "kubectl", wraps=target.kubectl) as kubectl:
                yaml, items, image = target.rendered()
                self.assertIn("kind: Deployment", yaml)
                self.assertEqual(image, values["DEPLOY_IMAGE_REF"])
                self.assertEqual(len(items), 5)
                deployment_item = deployment.resource(items, "Deployment", "local-dev-product-api")
                config = next(item for item in items if item["kind"] == "ConfigMap")
                self.assertEqual(config["data"]["SERVICE_VERSION"], "git-4c1470549413")
                self.assertEqual(config["data"]["DEPLOYMENT_ENVIRONMENT"], "local-dev")
                for metadata in (
                    deployment_item["metadata"],
                    deployment_item["spec"]["template"]["metadata"],
                ):
                    self.assertEqual(
                        metadata["labels"]["app.kubernetes.io/version"], "git-4c1470549413"
                    )
                self.assertNotIn("git-000000000000", yaml)
                for rejected in (
                    "insurance-hub-product-api:1.0.0-local.000000000000",
                    "insurance-hub-product-api:git-4c1470549413",
                ):
                    os.environ["DEPLOY_IMAGE_REF"] = rejected
                    with self.assertRaisesRegex(deployment.DeploymentError, "exact local Product"):
                        target.rendered()
                self.assertTrue(all(call.args[0] == "kustomize" for call in kubectl.call_args_list))

    def test_rendered_qa_inventory_applies_release_substitution(self) -> None:
        image = "ghcr.io/igor-baiborodine/insurance-hub/product-api:1.13.2@sha256:" + "b" * 64
        values = {
            "DEPLOY_ENV": "qa",
            "DEPLOY_CONTEXT": "qa-insurance-hub",
            "DEPLOY_SVC_NS": "qa-svc",
            "DEPLOY_DATA_NS": "qa-data",
            "DEPLOY_IMAGE_REF": image,
            "DEPLOY_SOURCE_REVISION": "a" * 40,
        }
        rendered = deployment.run(
            ["kubectl", "kustomize", str(deployment.ROOT / "k8s/overlays/qa/svc/product")]
        )
        pinned = Path("/pinned/k8s/overlays/qa/svc/product")

        def release_render(selected_target, render):
            # The pinned overlay goes through Product's own kustomize call.
            self.assertIs(selected_target, target)
            self.assertEqual(render(pinned), rendered)
            return rendered.replace("${PRODUCT_SERVICE_VERSION}", "git-aaaaaaaaaaaa")

        with (
            patch.dict(os.environ, values),
            patch.object(deployment.engine, "release_image", return_value=image),
            patch.object(deployment.engine, "release_render", side_effect=release_render),
        ):
            target = deployment.Target()
            with patch.object(target, "kubectl", return_value=rendered) as kubectl:
                yaml, items, selected = target.rendered()
                kubectl.assert_called_with("kustomize", str(pinned))
                digest_only = image.replace(":1.13.2@", "@")
                os.environ["DEPLOY_IMAGE_REF"] = digest_only
                with (
                    patch.object(deployment.engine, "release_image", return_value=digest_only),
                    self.assertRaisesRegex(deployment.DeploymentError, "semantic tag with its"),
                ):
                    target.rendered()
        config = next(item for item in items if item["kind"] == "ConfigMap")
        self.assertEqual(selected, image)
        self.assertEqual(config["data"]["SERVICE_VERSION"], "git-aaaaaaaaaaaa")
        self.assertNotIn("${PRODUCT_SERVICE_VERSION}", yaml)

    def test_target_requires_exact_coordinates_before_kubectl(self) -> None:
        with patch.dict(os.environ, {}, clear=True):
            with self.assertRaisesRegex(deployment.DeploymentError, "DEPLOY_ENV"):
                deployment.Target()
        for bad in ("qa", "../product", ""):
            with patch.dict(
                os.environ, {"DEPLOY_ENV": "local-dev", "DEPLOY_CONTEXT": bad}, clear=True
            ):
                with self.assertRaisesRegex(deployment.DeploymentError, "DEPLOY_CONTEXT"):
                    deployment.Target()

    def test_active_context_and_namespace_are_never_switched(self) -> None:
        target = deployment.Target.__new__(deployment.Target)
        target.context = "kind-local-dev-insurance-hub"
        target.namespace = "local-dev-all"
        target.data_namespace = "local-dev-all"
        with (
            patch.object(deployment, "run", return_value="qa-insurance-hub"),
            patch.object(target, "json") as kubernetes,
        ):
            with self.assertRaisesRegex(deployment.DeploymentError, "active Kubernetes context"):
                target.coordinates()
            kubernetes.assert_not_called()
        with (
            patch.object(deployment, "run", side_effect=[target.context, "default"]),
            patch.object(target, "json") as kubernetes,
        ):
            with self.assertRaisesRegex(deployment.DeploymentError, "active Kubernetes namespace"):
                target.coordinates()
            kubernetes.assert_not_called()

    def test_snapshot_rejects_unexpected_output_fields(self) -> None:
        safe = {
            "roles": {"roles": [], "memberships": [], "target": {}},
            "secrets": {},
            "productTable": True,
            "statementTimeouts": {"go_product_reader": "6s"},
            "product": {
                "rows": 4,
                "catalog": "a" * 32,
                "columns": "b" * 32,
                "tableOwner": "product",
            },
        }
        with patch.object(deployment, "resource_action", return_value=deployment.json.dumps(safe)):
            self.assertEqual(deployment.resource_snapshot(object()), safe)
        with patch.object(
            deployment,
            "resource_action",
            return_value=deployment.json.dumps({**safe, "database-url": "synthetic-secret"}),
        ):
            with self.assertRaisesRegex(deployment.DeploymentError, "unexpected state"):
                deployment.resource_snapshot(object())
        without_timeouts = {key: value for key, value in safe.items() if key != "statementTimeouts"}
        with patch.object(
            deployment, "resource_action", return_value=deployment.json.dumps(without_timeouts)
        ):
            with self.assertRaisesRegex(deployment.DeploymentError, "unexpected state"):
                deployment.resource_snapshot(object())

    def test_deployment_snapshot_hooks_use_the_resource_snapshot(self) -> None:
        target = object()
        snapshot = {"productTable": True}
        with patch.object(deployment, "resource_snapshot", return_value=snapshot) as inspect:
            self.assertIs(deployment.administration_snapshot(target), snapshot)
            self.assertIs(deployment.role_snapshot(target), snapshot)
        self.assertEqual(inspect.call_args_list, [call(target), call(target)])

    def test_volume_guard_accepts_kubernetes_default_and_rejects_other_secret(self) -> None:
        desired = [
            {
                "name": "postgres-ca",
                "secret": {"secretName": "reader", "items": [{"key": "ca.crt", "path": "ca.crt"}]},
            }
        ]
        actual = [{"name": "postgres-ca", "secret": {**desired[0]["secret"], "defaultMode": 420}}]
        self.assertTrue(deployment.matching_volumes(actual, desired))
        actual[0]["secret"]["secretName"] = "java-owner"
        self.assertFalse(deployment.matching_volumes(actual, desired))

    def test_declared_previous_image_is_allowed_only_during_local_termination(self) -> None:
        desired = "insurance-hub-product-api:git-222222222222"
        previous = "insurance-hub-product-api:git-111111111111"
        pod = {"metadata": {}, "spec": {"containers": [{"image": previous}]}}
        self.assertTrue(deployment.pod_image_allowed(pod, desired, previous, "local-dev", False))
        self.assertFalse(deployment.pod_image_allowed(pod, desired, previous, "local-dev", True))
        pod["metadata"]["deletionTimestamp"] = "2026-10-13T18:30:00Z"
        self.assertTrue(deployment.pod_image_allowed(pod, desired, previous, "local-dev", True))
        self.assertFalse(deployment.pod_image_allowed(pod, desired, previous, "qa", True))
        self.assertFalse(deployment.pod_image_allowed(pod, desired, "", "local-dev", True))

    def test_reader_secret_guard_rejects_extra_key_before_docker(self) -> None:
        target = deployment.Target.__new__(deployment.Target)
        target.secret = "local-dev-product-postgres-reader-creds"
        target.environment = "local-dev"
        target.json = lambda *args: {
            "kind": "Secret",
            "data": {
                "database-url": "synthetic-secret",
                "ca.crt": "test-ca",
                "owner-password": "synthetic-secret",
            },
        }
        with patch.object(deployment, "run") as command:
            with self.assertRaisesRegex(deployment.DeploymentError, "unexpected keys"):
                deployment.secret_and_image(target, "insurance-hub-product-api:git-123456789abc")
            command.assert_not_called()

    def test_versioned_local_image_must_match_its_source_label(self) -> None:
        target = deployment.Target.__new__(deployment.Target)
        target.secret = "local-dev-product-postgres-reader-creds"
        target.environment = "local-dev"
        target.json = lambda *args: {
            "kind": "Secret",
            "data": {"database-url": "synthetic-secret", "ca.crt": "test-ca"},
        }
        image = "insurance-hub-product-api:1.9.0-local.c977bbcd879d"
        details = {
            "Config": {
                "Labels": {
                    "org.opencontainers.image.revision": "c977bbcd879d620e64855f46a85bc717362d5f81"
                }
            }
        }
        with patch.object(deployment, "run", return_value=deployment.json.dumps([details])):
            deployment.secret_and_image(target, image)
            with self.assertRaisesRegex(deployment.DeploymentError, "source revision differs"):
                deployment.secret_and_image(
                    target, "insurance-hub-product-api:1.9.0-local.000000000000"
                )
            with self.assertRaisesRegex(deployment.DeploymentError, "versioned tag"):
                deployment.secret_and_image(target, "insurance-hub-product-api:1.9.0")

    def test_qa_mutation_rejected_before_cluster_access(self) -> None:
        values = {
            "DEPLOY_ENV": "qa",
            "DEPLOY_CONTEXT": "qa-insurance-hub",
            "DEPLOY_SVC_NS": "qa-svc",
            "DEPLOY_DATA_NS": "qa-data",
        }
        with (
            patch.dict(os.environ, values, clear=True),
            patch.object(deployment.Target, "coordinates") as coordinates,
        ):
            for operation in ("image-load", "deploy", "stop"):
                with patch.object(sys, "argv", ["deployment.py", operation]):
                    with self.assertRaisesRegex(deployment.DeploymentError, "forbidden"):
                        deployment.main()
            coordinates.assert_not_called()

    def test_qa_release_owner_requires_matching_source_dependency_and_digest(self) -> None:
        with patch.dict(
            os.environ,
            {
                "DEPLOY_ENV": "qa",
                "DEPLOY_CONTEXT": "qa-insurance-hub",
                "DEPLOY_SVC_NS": "qa-svc",
                "DEPLOY_DATA_NS": "qa-data",
            },
        ):
            target = deployment.Target()
        revision = "a" * 40
        release_id = "0123456789abcdef"
        identity = release_id + "0" * 48
        ready = {"conditions": [{"type": "Ready", "status": "True"}]}
        annotation = {"insurance-hub.io/release-identity": identity}
        source_ref = {"kind": "GitRepository", "name": f"qa-product-release-{release_id}"}
        state = {
            ("kustomization", "qa-product-api", "-n", "flux-system", "--ignore-not-found"): {
                "kind": "Kustomization",
                "metadata": {"annotations": annotation},
                "spec": {
                    "path": "./k8s/overlays/qa/svc/product",
                    "sourceRef": source_ref,
                    "dependsOn": [{"name": f"qa-product-init-{release_id}-a2"}],
                    "images": [
                        {
                            "name": "insurance-hub-product-api",
                            "newName": "ghcr.io/igor-baiborodine/insurance-hub/product-api",
                            "digest": "sha256:" + "c" * 64,
                        }
                    ],
                },
                "status": ready,
            },
            ("gitrepository", f"qa-product-release-{release_id}", "-n", "flux-system"): {
                "metadata": {"annotations": annotation},
                "spec": {"ref": {"commit": revision}},
                "status": {**ready, "artifact": {"revision": "sha1:" + revision}},
            },
            ("kustomization", f"qa-product-init-{release_id}-a2", "-n", "flux-system"): {
                "metadata": {"annotations": annotation},
                "spec": {
                    "path": "./k8s/overlays/qa/svc/product/administration",
                    "sourceRef": source_ref,
                    "images": [
                        {
                            "name": "insurance-hub-product-api",
                            "newName": "ghcr.io/igor-baiborodine/insurance-hub/product-api",
                            "digest": "sha256:" + "c" * 64,
                        }
                    ],
                },
                "status": ready,
            },
        }
        target.json = lambda *args: deepcopy(state[args[1:]])
        with patch.dict(os.environ, {"DEPLOY_SOURCE_REVISION": revision}, clear=False):
            target.flux_source()
            state[("kustomization", "qa-product-api", "-n", "flux-system", "--ignore-not-found")][
                "spec"
            ]["dependsOn"] = [{"name": "qa-product-init-stale-a1"}]
            with self.assertRaisesRegex(deployment.DeploymentError, "prerequisite identity"):
                target.flux_source()

    def test_route_reference_is_exact(self) -> None:
        names = {"qa-product-api", "qa-product-api-management"}
        self.assertFalse(
            deployment.refers_to_go({"backendRefs": [{"name": "qa-product-api-shadow"}]}, names)
        )
        self.assertTrue(
            deployment.refers_to_go(
                {"rules": [{"backendRefs": [{"name": "qa-product-api"}]}]}, names
            )
        )
        self.assertTrue(
            deployment.refers_to_go({"serviceName": "qa-product-api-management"}, names)
        )

    def test_effective_route_scan_rejects_go_backend(self) -> None:
        target = deployment.Target.__new__(deployment.Target)
        target.context = "qa-insurance-hub"
        target.business = "qa-product-api"
        target.management = "qa-product-api-management"
        seen = []

        def listing(*args):
            seen.append(args)
            if args[1] == "httproutes":
                return {
                    "items": [{"spec": {"rules": [{"backendRefs": [{"name": "qa-product-api"}]}]}}]
                }
            return {"items": []}

        target.json = listing
        resources = "ingresses.networking.k8s.io\ngateways.gateway.networking.k8s.io\nhttproutes.gateway.networking.k8s.io\n"
        with patch.object(deployment, "run", return_value=resources):
            with self.assertRaisesRegex(deployment.DeploymentError, "httproute routes"):
                target.routes()
        self.assertIn(("get", "httproutes", "--all-namespaces"), seen)

    def test_owned_forwards_close_after_partial_failure(self) -> None:
        target = deployment.Target.__new__(deployment.Target)
        target.context = "kind-local-dev-insurance-hub"
        target.namespace = "local-dev-all"
        target.business = "local-dev-product-api"
        target.management = "local-dev-product-api-management"

        class Child:
            def __init__(self, failed: bool) -> None:
                self.failed = failed
                self.terminated = False
                self.waited = False

            def poll(self) -> int | None:
                return 1 if self.failed else (0 if self.terminated else None)

            def terminate(self) -> None:
                self.terminated = True

            def wait(self, timeout: int) -> int:
                self.waited = True
                return 0

        first, second = Child(False), Child(True)
        with (
            patch.object(deployment.subprocess, "Popen", side_effect=[first, second]),
            patch.object(deployment.socket, "create_connection", return_value=nullcontext()),
        ):
            with self.assertRaisesRegex(deployment.DeploymentError, "port-forward for grpc exited"):
                with deployment.forwards(target):
                    pass
        self.assertTrue(first.terminated)
        self.assertTrue(first.waited and second.waited)

    def test_forwards_use_business_80_and_management_8081(self) -> None:
        target = deployment.Target.__new__(deployment.Target)
        target.context = "kind-local-dev-insurance-hub"
        target.namespace = "local-dev-all"
        target.business = "local-dev-product-api"
        target.management = "local-dev-product-api-management"
        commands = []

        class Child:
            terminated = False

            def poll(self) -> int | None:
                return 0 if self.terminated else None

            def terminate(self) -> None:
                self.terminated = True

            def wait(self, timeout: int) -> int:
                return 0

        def start(command, **_kwargs):
            commands.append(command)
            return Child()

        with (
            patch.object(deployment.subprocess, "Popen", side_effect=start),
            patch.object(deployment.socket, "create_connection", return_value=nullcontext()),
        ):
            with deployment.forwards(target) as ports:
                self.assertEqual(set(ports), {"http", "grpc", "health"})
        self.assertEqual(
            [(command[8], command[9].split(":")[-1]) for command in commands],
            [
                ("service/local-dev-product-api", "80"),
                ("service/local-dev-product-api", "9090"),
                ("service/local-dev-product-api-management", "8081"),
            ],
        )

    def test_gateway_route_requires_serving_mounted_override(self) -> None:
        target = deployment.Target.__new__(deployment.Target)
        target.prefix = "qa-"
        target.namespace = "qa-svc"
        target.business = "qa-product-api"
        config_name = "qa-gateway-product-route-config-h5t75t5b9d"
        config = (
            "micronaut:\n  http:\n    services:\n      product-service:\n"
            "        urls:\n"
            "          - http://qa-product-api.qa-svc.svc.cluster.local:80\n"
        )
        spec = {
            "containers": [
                {
                    "env": [
                        {
                            "name": "MICRONAUT_CONFIG_FILES",
                            "value": "/etc/product-route/application.yml",
                        }
                    ],
                    "volumeMounts": [
                        {
                            "name": "product-route-config",
                            "mountPath": "/etc/product-route",
                            "readOnly": True,
                        }
                    ],
                }
            ],
            "volumes": [{"name": "product-route-config", "configMap": {"name": config_name}}],
        }
        state = {
            ("deployment", "qa-agent-portal-gateway-legacy"): {
                "metadata": {"generation": 2},
                "spec": {"replicas": 1, "template": {"spec": spec}},
                "status": {"observedGeneration": 2, "readyReplicas": 1, "updatedReplicas": 1},
            },
            ("configmap", config_name): {"data": {"application.yml": config}},
            ("pods", "-l", "app.kubernetes.io/name=agent-portal-gateway-legacy"): {
                "items": [
                    {
                        "metadata": {"name": "qa-gateway-1", "uid": "one"},
                        "spec": spec,
                        "status": {
                            "phase": "Running",
                            "podIP": "10.0.0.1",
                            "containerStatuses": [{"ready": True, "imageID": "gateway@sha256:abc"}],
                        },
                    }
                ]
            },
            ("endpointslices", "-l", "kubernetes.io/service-name=qa-agent-portal-gateway-legacy"): {
                "items": [
                    {"endpoints": [{"conditions": {"ready": True}, "addresses": ["10.0.0.1"]}]}
                ]
            },
        }
        target.json = lambda _verb, *args: state[args]
        target.kubectl = lambda *_args, **_kwargs: config
        self.assertEqual(target.gateway_route()["gateway_pods"][0]["uid"], "one")
        pod_spec = deepcopy(spec)
        pod_spec["volumes"].append(
            {"name": "kube-api-access-example", "projected": {"sources": []}}
        )
        pod_spec["containers"][0]["volumeMounts"].append(
            {
                "name": "kube-api-access-example",
                "mountPath": "/var/run/secrets/kubernetes.io/serviceaccount",
                "readOnly": True,
            }
        )
        state[("pods", "-l", "app.kubernetes.io/name=agent-portal-gateway-legacy")]["items"][0][
            "spec"
        ] = pod_spec
        self.assertEqual(target.gateway_route()["gateway_pods"][0]["uid"], "one")
        pod_spec["volumes"][0]["configMap"]["name"] = "stale-product-route"
        with self.assertRaisesRegex(deployment.DeploymentError, "stale override"):
            target.gateway_route()
        pod_spec["volumes"][0]["configMap"]["name"] = config_name
        pod_spec["containers"][0]["volumeMounts"][0]["mountPath"] = "/stale-product-route"
        with self.assertRaisesRegex(deployment.DeploymentError, "stale override"):
            target.gateway_route()
        pod_spec["containers"][0]["volumeMounts"][0]["mountPath"] = "/etc/product-route"
        state[("configmap", config_name)]["data"]["application.yml"] = config.replace(
            "qa-product-api", "qa-other-product-api"
        )
        with self.assertRaisesRegex(deployment.DeploymentError, "does not select the Product API"):
            target.gateway_route()
        state[("configmap", config_name)]["data"]["application.yml"] = config
        target.kubectl = lambda *_args, **_kwargs: "wrong mounted bytes"
        with self.assertRaisesRegex(deployment.DeploymentError, "mounted Product override differs"):
            target.gateway_route()

    def test_live_accepts_other_secret_references_only_before_replacement(self) -> None:
        # given the local-dev render and a live Deployment that still uses other Secret names
        overlay = Path(__file__).resolve().parents[3] / "k8s/overlays/local-dev/svc/product"
        rendered = subprocess.run(
            [os.environ.get("KUBECTL", "kubectl"), "kustomize", str(overlay)],
            check=True,
            capture_output=True,
            text=True,
        ).stdout
        documents = deployment.documents(rendered)
        desired = deployment.resource(documents, "Deployment", "local-dev-product-api")
        live = deepcopy(desired)
        template = live["spec"]["template"]["spec"]
        for volume in template["volumes"]:
            if volume.get("secret"):
                volume["secret"]["secretName"] = "local-dev-previous-creds"
        for variable in template["containers"][0]["env"]:
            if variable.get("valueFrom", {}).get("secretKeyRef"):
                variable["valueFrom"]["secretKeyRef"]["name"] = "local-dev-previous-creds"
        target = deployment.Target.__new__(deployment.Target)
        target.environment = "local-dev"
        target.prefix = "local-dev-"
        target.mode = "direct"
        target.deployment = "local-dev-product-api"

        def json(_operation, kind, name, *_arguments):
            if kind == "deployment":
                return live
            raise AssertionError("checked past the Deployment")

        target.json = json

        # when / then the replacement may switch the references
        with self.assertRaisesRegex(AssertionError, "checked past the Deployment"):
            target.live(documents, require_deployment=False)
        # and verification after it requires the rendered references
        with (
            patch.object(deployment, "published_image_digest", return_value=""),
            self.assertRaisesRegex(deployment.DeploymentError, "CA volume differs"),
        ):
            target.live(documents, require_deployment=True)

    def test_live_accepts_the_predecessor_runtime_version_only_before_replacement(self) -> None:
        # given a rendered ConfigMap whose live copy still names the declared predecessor
        previous = "insurance-hub-product-api:1.0.0-local.08140dbf4017"
        expected = {
            "kind": "ConfigMap",
            "metadata": {"name": "local-dev-product-config-hash"},
            "data": {"SERVICE_NAME": "product-service", "SERVICE_VERSION": "git-749f7029ec90"},
        }
        live = deepcopy(expected)
        live["data"]["SERVICE_VERSION"] = "git-08140dbf4017"
        target = deployment.Target.__new__(deployment.Target)
        target.mode = "direct"
        target.deployment = "local-dev-product-api"
        target.business = target.deployment
        target.management = target.deployment + "-management"

        def json(_operation, kind, *_arguments):
            if kind == "deployment":
                return {}
            if kind == "configmap":
                return live
            raise AssertionError("checked past the ConfigMap")

        target.json = json

        # when / then the replacement may update its runtime version
        with (
            patch.dict(os.environ, {"DEPLOY_PREVIOUS_IMAGE_REF": previous}, clear=True),
            self.assertRaisesRegex(AssertionError, "checked past the ConfigMap"),
        ):
            target.live([expected], require_deployment=False)
        # and any other difference, or an undeclared predecessor, is still rejected
        for environment, version in (
            ({"DEPLOY_PREVIOUS_IMAGE_REF": previous}, "git-111111111111"),
            ({}, "git-08140dbf4017"),
        ):
            live["data"]["SERVICE_VERSION"] = version
            with (
                patch.dict(os.environ, environment, clear=True),
                self.assertRaisesRegex(deployment.DeploymentError, "ConfigMap differs"),
            ):
                target.live([expected], require_deployment=False)

    def test_live_accepts_predecessor_pods_with_other_secret_references(self) -> None:
        # given the local-dev render and a running predecessor Pod with other Secret names
        overlay = Path(__file__).resolve().parents[3] / "k8s/overlays/local-dev/svc/product"
        rendered = subprocess.run(
            [os.environ.get("KUBECTL", "kubectl"), "kustomize", str(overlay)],
            check=True,
            capture_output=True,
            text=True,
        ).stdout
        documents = deployment.documents(rendered)
        template = deployment.resource(documents, "Deployment", "local-dev-product-api")["spec"][
            "template"
        ]
        previous = "insurance-hub-product-api:1.0.0-local.08140dbf4017"
        pod = {"metadata": deepcopy(template["metadata"]), "spec": deepcopy(template["spec"])}
        pod["spec"]["containers"][0]["image"] = previous
        for volume in pod["spec"]["volumes"]:
            if volume.get("secret"):
                volume["secret"]["secretName"] = "local-dev-previous-creds"
        for variable in pod["spec"]["containers"][0]["env"]:
            if variable.get("valueFrom", {}).get("secretKeyRef"):
                variable["valueFrom"]["secretKeyRef"]["name"] = "local-dev-previous-creds"
        target = deployment.Target.__new__(deployment.Target)
        target.environment = "local-dev"
        target.prefix = "local-dev-"
        target.mode = "direct"
        target.deployment = "local-dev-product-api"
        target.business = target.deployment
        target.management = target.deployment + "-management"

        def json(_operation, kind, *_arguments):
            if kind == "services":
                return {"items": []}
            if kind == "pods":
                return {"items": [pod]}
            if kind in {"deployment", "configmap", "service"}:
                return {}
            raise AssertionError("checked past the Pods")

        target.json = json

        with patch.dict(os.environ, {"DEPLOY_PREVIOUS_IMAGE_REF": previous}, clear=True):
            # when / then the predecessor Pod may still use its Secret references
            with self.assertRaisesRegex(AssertionError, "checked past the Pods"):
                target.live(documents, require_deployment=False)
            # and a Pod of the rendered image must use the rendered references
            pod["spec"]["containers"][0]["image"] = template["spec"]["containers"][0]["image"]
            with self.assertRaisesRegex(deployment.DeploymentError, "security settings differ"):
                target.live(documents, require_deployment=False)
            pod["spec"]["containers"][0]["image"] = previous
            # and its security settings stay exact
            pod["spec"]["securityContext"] = {"runAsNonRoot": False}
            with self.assertRaisesRegex(deployment.DeploymentError, "security settings differ"):
                target.live(documents, require_deployment=False)

    def test_live_rejects_external_exposure(self) -> None:
        target = deployment.Target.__new__(deployment.Target)
        target.environment = "local-dev"
        target.prefix = "local-dev-"
        target.deployment = "local-dev-product-api"
        target.business = target.deployment
        target.management = target.deployment + "-management"
        labels = {"app.kubernetes.io/name": "product-api", "app.kubernetes.io/component": "api"}
        deployment_doc = {
            "kind": "Deployment",
            "metadata": {
                "name": target.deployment,
                "labels": {"app.kubernetes.io/instance": "insurance-hub-product-api"},
            },
            "spec": {
                "selector": {"matchLabels": labels},
                "template": {
                    "metadata": {
                        "labels": {
                            **labels,
                            "app.kubernetes.io/instance": "insurance-hub-product-api",
                        }
                    },
                    "spec": {
                        "containers": [{"image": "insurance-hub-product-api:git-123456789abc"}]
                    },
                },
            },
        }
        services = [
            {
                "kind": "Service",
                "metadata": {
                    "name": name,
                    "labels": {"app.kubernetes.io/instance": "insurance-hub-product-api"},
                },
                "spec": {"type": "ClusterIP", "selector": labels, "ports": [{"port": port}]},
            }
            for name, port in ((target.business, 80), (target.management, 8081))
        ]
        config = {
            "kind": "ConfigMap",
            "metadata": {"name": "local-dev-product-config-hash"},
            "data": {"SERVICE_NAME": "product-service"},
        }
        items = [deployment_doc, *services, config]
        state = {
            ("deployment", "local-dev-product-api", "--ignore-not-found"): {},
            ("service", target.business, "--ignore-not-found"): {
                "kind": "Service",
                "metadata": {"labels": {"app.kubernetes.io/instance": "insurance-hub-product-api"}},
                "spec": services[0]["spec"],
            },
            ("service", target.management, "--ignore-not-found"): {
                "kind": "Service",
                "metadata": {"labels": {"app.kubernetes.io/instance": "insurance-hub-product-api"}},
                "spec": services[1]["spec"],
            },
            ("pods", "-l", "app.kubernetes.io/name=product-api"): {"items": []},
            ("endpointslices", "-l", "kubernetes.io/service-name=local-dev-product-api"): {
                "items": []
            },
            ("configmap", "local-dev-product-config-hash", "--ignore-not-found"): {
                "kind": "ConfigMap",
                "data": config["data"],
            },
            ("services",): {"items": []},
            ("deployment", "local-dev-agent-portal-gateway-legacy"): {
                "spec": {
                    "template": {
                        "spec": {
                            "containers": [
                                {"env": [{"name": "MICRONAUT_ENVIRONMENTS", "value": "local-dev"}]}
                            ]
                        }
                    }
                },
                "status": {"readyReplicas": 1},
            },
        }
        target.json = lambda *args: state[args[1:]]
        target.routes = lambda: None
        target.live(items, require_deployment=False)
        state[("service", target.business, "--ignore-not-found")]["spec"] = {
            **services[0]["spec"],
            "type": "LoadBalancer",
        }
        with self.assertRaisesRegex(deployment.DeploymentError, "external exposure"):
            target.live(items, require_deployment=False)
        state[("service", target.business, "--ignore-not-found")]["spec"] = {
            **services[0]["spec"],
            "selector": {**labels, "app.kubernetes.io/part-of": "insurance-hub"},
        }
        target.live(items, require_deployment=False)
        business = state[("service", target.business, "--ignore-not-found")]
        business["metadata"] = {"labels": {"app.kubernetes.io/instance": "other"}}
        with self.assertRaisesRegex(deployment.DeploymentError, "different workload identity"):
            target.live(items, require_deployment=False)
        business["metadata"] = {
            "labels": {"app.kubernetes.io/instance": "insurance-hub-product-api"}
        }
        business["spec"] = services[0]["spec"]
        state[("services",)] = {
            "items": [
                {
                    "metadata": {"name": "extra-public"},
                    "spec": {"type": "LoadBalancer", "selector": labels},
                }
            ]
        }
        with self.assertRaisesRegex(deployment.DeploymentError, "unexpected Service"):
            target.live(items, require_deployment=False)

    def test_qa_live_requires_published_digest_before_cluster_reads(self) -> None:
        values = {
            "DEPLOY_ENV": "qa",
            "DEPLOY_CONTEXT": "qa-insurance-hub",
            "DEPLOY_SVC_NS": "qa-svc",
            "DEPLOY_DATA_NS": "qa-data",
        }
        for digest in (None, "sha256:" + "A" * 64, "c" * 64):
            # given
            environment = values if digest is None else {**values, "DEPLOY_IMAGE_DIGEST": digest}
            with self.subTest(digest=digest), patch.dict(os.environ, environment, clear=True):
                target = deployment.Target()
                with patch.object(target, "json") as read:
                    # when / then
                    with self.assertRaisesRegex(deployment.DeploymentError, "DEPLOY_IMAGE_DIGEST"):
                        target.live([], require_deployment=True)
                    read.assert_not_called()

    def test_published_digest_applies_only_to_running_qa_releases(self) -> None:
        # given
        digest = "sha256:" + "d" * 64
        with patch.dict(os.environ, {"DEPLOY_IMAGE_DIGEST": digest}, clear=True):
            # when / then
            self.assertEqual(deployment.published_image_digest("flux"), digest)
        with patch.dict(os.environ, {}, clear=True):
            self.assertEqual(deployment.published_image_digest("direct"), "")

    def test_running_pods_must_report_the_published_digest(self) -> None:
        # given
        digest = "sha256:" + "d" * 64
        repository = "ghcr.io/igor-baiborodine/insurance-hub/product-api"

        def pod(image_id: str, *, terminating: bool = False) -> dict:
            metadata = {"deletionTimestamp": "2026-11-19T00:00:00Z"} if terminating else {}
            return {"metadata": metadata, "status": {"containerStatuses": [{"imageID": image_id}]}}

        accepted = {
            "repository-qualified": [pod(f"{repository}@{digest}")],
            "bare digest": [pod(digest)],
            "terminating predecessor": [
                pod(f"{repository}@{digest}"),
                pod(f"{repository}@sha256:" + "e" * 64, terminating=True),
            ],
        }
        rejected = {
            "one of two differs": [
                pod(f"{repository}@{digest}"),
                pod(f"{repository}@sha256:" + "e" * 64),
            ],
            "status missing": [{"metadata": {}, "status": {}}],
        }

        # when / then
        for name, pods in accepted.items():
            with self.subTest(name):
                deployment.require_running_image_digest(pods, digest)
        for name, pods in rejected.items():
            with (
                self.subTest(name),
                self.assertRaisesRegex(deployment.DeploymentError, "image digest differs"),
            ):
                deployment.require_running_image_digest(pods, digest)


POD_UID = "0f1e2d3c-4b5a-4968-8776-655443322110"


def identity_items() -> list[dict]:
    return [
        {
            "kind": "Deployment",
            "metadata": {"name": "qa-product-api"},
            "spec": {
                "selector": {"matchLabels": {"app.kubernetes.io/name": "product-api"}},
                "template": {"spec": {"containers": [{"name": "product-api"}]}},
            },
        },
        {
            "kind": "ConfigMap",
            "metadata": {"name": "qa-product-config-abcdefghij"},
            "data": {"SERVICE_VERSION": "git-4079e433eff3"},
        },
    ]


def startup_record(**changes: str) -> str:
    record = {
        "msg": "service started",
        "service_name": "product-service",
        "service_namespace": "insurance-hub",
        "service_version": "git-4079e433eff3",
        "service_instance_id": POD_UID,
        "deployment_environment_name": "qa",
        "service_implementation": "go",
    }
    return deployment.json.dumps(record | changes)


class IdentityTarget:
    environment = "qa"
    deployment = "qa-product-api"

    def __init__(self, logs: str) -> None:
        self.logs = logs
        self.calls: list[tuple[str, ...]] = []

    def json(self, *arguments: str) -> dict:
        self.calls.append(arguments)
        return {"items": [{"metadata": {"name": "qa-product-api-abc", "uid": POD_UID}}]}

    def kubectl(self, *arguments: str) -> str:
        self.calls.append(arguments)
        return self.logs


class RuntimeIdentityTests(unittest.TestCase):
    def test_accepts_the_startup_record_of_the_running_pod(self) -> None:
        # given: a Pod whose startup record carries its UID and the deployed version
        target = IdentityTarget("not json\n" + startup_record() + "\n")

        # when
        identity = deployment.verify_runtime_identity(target, identity_items())

        # then
        self.assertEqual(identity["service_instance_id"], POD_UID)
        self.assertEqual(identity["service_version"], "git-4079e433eff3")
        self.assertIn(("logs", "pod/qa-product-api-abc", "-c", "product-api"), target.calls)

    def test_rejects_a_pod_without_its_deployed_identity(self) -> None:
        for logs in (
            startup_record(service_instance_id="local-1234"),
            startup_record(service_version="git-000000000001"),
            startup_record(deployment_environment_name="local-dev"),
            startup_record(msg="request completed"),
            "",
        ):
            with self.subTest(logs=logs):
                # given / when / then
                with self.assertRaisesRegex(deployment.DeploymentError, "runtime identity differs"):
                    deployment.verify_runtime_identity(IdentityTarget(logs), identity_items())


if __name__ == "__main__":
    unittest.main()
