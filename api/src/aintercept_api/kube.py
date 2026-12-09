"""Read-only access to the API's own namespace in Kubernetes, for the MCP workloads tool (docs/MCP.md):
GETs on pods, events, deployments, replicasets and statefulsets, with the pod's ServiceAccount token
and the cluster's CA, over the standard library's HTTP client. The chart's Role (api-rbac.yaml, with
api.mcp.enabled) allows exactly those reads and nothing else. Outside Kubernetes there's no Kube, and
the tool says it's unavailable."""

from __future__ import annotations

import json
import pathlib
import ssl
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Mapping
from typing import Any

SERVICE_ACCOUNT = pathlib.Path("/var/run/secrets/kubernetes.io/serviceaccount")
TIMEOUT_S = 10.0
MAX_BYTES = 16 * 1024 * 1024  # one list's answer

# What the Role grants, and all this client asks for: (API prefix, resource).
RESOURCES = {
    "pods": "/api/v1",
    "events": "/api/v1",
    "deployments": "/apis/apps/v1",
    "replicasets": "/apis/apps/v1",
    "statefulsets": "/apis/apps/v1",
}


class KubeError(Exception):
    """A Kubernetes API call that failed: its HTTP status and reason, or the connection's error. Never
    the answer's body (a Status message can name resources) or the token."""

    def __init__(self, status: int | None, reason: str) -> None:
        super().__init__(f"HTTP {status} {reason}" if status else reason)
        self.status, self.reason = status, reason


class Kube:
    """The namespace's API, as the pod's ServiceAccount."""

    def __init__(self, base: str, namespace: str, token_file: pathlib.Path, ca_file: pathlib.Path) -> None:
        self.base, self.namespace, self.token_file = base, namespace, token_file
        self.ssl = ssl.create_default_context(cafile=str(ca_file))

    @classmethod
    def from_env(cls, env: Mapping[str, str], sa: pathlib.Path = SERVICE_ACCOUNT) -> Kube | None:
        """In a pod with a mounted ServiceAccount token (the chart mounts the API's only with MCP on):
        the in-cluster API server, the token, the CA and the namespace. Else None."""
        host, port = env.get("KUBERNETES_SERVICE_HOST"), env.get("KUBERNETES_SERVICE_PORT")
        if not host or not port or not all((sa / f).is_file() for f in ("token", "ca.crt", "namespace")):
            return None
        hostport = f"[{host}]:{port}" if ":" in host else f"{host}:{port}"
        return cls(f"https://{hostport}", (sa / "namespace").read_text().strip(), sa / "token", sa / "ca.crt")

    def list(self, resource: str, **query: str) -> list[dict[str, Any]]:
        """One page of the namespace's resource (query: limit, labelSelector, fieldSelector)."""
        prefix = RESOURCES[resource]  # nothing else is ever asked for
        path = f"{prefix}/namespaces/{urllib.parse.quote(self.namespace)}/{resource}"
        url = self.base + path + ("?" + urllib.parse.urlencode(query) if query else "")
        # The token is re-read each time: the kubelet rotates a projected token.
        token = self.token_file.read_text().strip()
        req = urllib.request.Request(  # noqa: S310 (https to the API server only: base is built from_env)
            url, headers={"Authorization": "Bearer " + token, "Accept": "application/json"}, method="GET"
        )
        try:
            with urllib.request.urlopen(req, timeout=TIMEOUT_S, context=self.ssl) as r:  # noqa: S310
                body = json.loads(r.read(MAX_BYTES + 1)[:MAX_BYTES])
        except urllib.error.HTTPError as e:
            raise KubeError(e.code, e.reason or "") from None
        except (urllib.error.URLError, OSError, ValueError) as e:
            reason = getattr(e, "reason", None) or e
            raise KubeError(None, str(reason)) from None
        items = body.get("items") if isinstance(body, dict) else None
        return [i for i in items or [] if isinstance(i, dict)]
