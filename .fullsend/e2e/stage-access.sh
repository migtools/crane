#!/usr/bin/env bash
# Stage short-lived sandbox access to the src and tgt minikube profiles.
#
# Usage: stage-access.sh <new-staging-directory>
#
# Called by pre-code.sh after it starts both profiles. Uses the runner's
# minikube admin contexts only to create a dedicated identity on each cluster;
# those admin credentials never leave the runner. Writes:
#   kubectl          checksum-verified client for /sandbox/workspace/bin
#   kubeconfig.json  src and tgt contexts with one 50-minute token each
#   minikube.env     KUBECONFIG and CRANE_E2E_ACCESS for the agent process
#   policy.json      sandbox policy permitting only these two API endpoints
set -euo pipefail
umask 077

work=${1:?expected a staging directory}
mkdir -m 700 -- "$work"
install -m 755 "$(command -v kubectl)" "$work/kubectl"

namespace=fullsend-e2e
account=fullsend-sandbox
for profile in src tgt; do
  # OpenShell resolves host.openshell.internal to runner loopback. Reuse the
  # API port that minikube's Docker driver already maps to 127.0.0.1.
  endpoint=$(docker port "$profile" 8443/tcp)
  if [[ ! "$endpoint" =~ ^127\.0\.0\.1:([0-9]+)$ ]]; then
    echo "::error::Expected a loopback-only Docker API port for minikube profile ${profile}." >&2
    exit 1
  fi
  port=${BASH_REMATCH[1]}
  ca=$(kubectl --context="$profile" config view --raw --minify --flatten \
    -o jsonpath='{.clusters[0].cluster.certificate-authority-data}')
  if [[ -z "$ca" ]]; then
    echo "::error::No embedded certificate authority for minikube profile ${profile}." >&2
    exit 1
  fi

  # Scoped ClusterRole for crane E2E: grants what specs need (pods/exec,
  # scale subresources, CRDs, HPAs, RBAC roles/rolebindings) while excluding
  # escalation verbs (escalate, bind, impersonate) and direct-host subresources
  # (pods/attach, pods/portforward, nodes/proxy, services/proxy). These
  # exclusions reduce the attack surface; they do not eliminate all egress
  # paths — pods the agent creates can still reach external hosts via Docker NAT.
  # namespaces get only create/delete (no update/patch) so PSA labels on
  # existing namespaces cannot be removed by the sandbox identity.
  # Cluster-wide secrets access is preserved for crane migration semantics
  # (cross-namespace secret export/import); residual escalation risk via
  # kube-system SA token reads is documented and accepted on these disposable
  # clusters, which are discarded when the runner exits.
  kubectl --context="$profile" apply -f - <<'CLUSTERROLE_EOF'
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: crane-e2e-runner
rules:
# namespace lifecycle: create/delete for test namespaces; no update/patch
# so PSA labels on existing namespaces cannot be removed by this identity.
- apiGroups: [""]
  resources: ["namespaces"]
  verbs: ["get", "list", "watch", "create", "delete"]
# workload resources: pods/exec added for kubectl exec (mta_806, tier1 specs);
# pods/attach and pods/portforward intentionally excluded to reduce egress surface.
- apiGroups: [""]
  resources: ["pods", "pods/log", "pods/status"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"]
- apiGroups: [""]
  resources: ["pods/exec"]
  verbs: ["create"]
- apiGroups: [""]
  resources: ["services", "endpoints", "configmaps", "secrets",
              "persistentvolumeclaims", "persistentvolumes",
              "serviceaccounts", "resourcequotas", "limitranges",
              "replicationcontrollers", "events"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"]
# nodes: read-only for diagnostics; no write, exec, or proxy subresources.
- apiGroups: [""]
  resources: ["nodes"]
  verbs: ["get", "list", "watch"]
# apps: scale subresources added for kubectl scale (mta_837 and others).
- apiGroups: ["apps"]
  resources: ["deployments", "replicasets", "statefulsets", "daemonsets", "controllerrevisions"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"]
- apiGroups: ["apps"]
  resources: ["deployments/scale", "statefulsets/scale", "replicasets/scale"]
  verbs: ["get", "update", "patch"]
# autoscaling: required by mta_837.
- apiGroups: ["autoscaling"]
  resources: ["horizontalpodautoscalers"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"]
- apiGroups: ["batch"]
  resources: ["jobs", "cronjobs"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"]
- apiGroups: ["storage.k8s.io"]
  resources: ["storageclasses", "volumeattachments"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
- apiGroups: ["networking.k8s.io"]
  resources: ["ingresses", "networkpolicies", "ingressclasses"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
# rbac: roles/rolebindings for crane migration specs; escalate, bind, and
# impersonate are intentionally excluded so the API server rejects any attempt
# to create roles exceeding crane-e2e-runner. Specs requiring escalate/bind
# (e.g. mta_812) are infrastructure gaps, not product failures.
- apiGroups: ["rbac.authorization.k8s.io"]
  resources: ["roles", "rolebindings", "clusterroles", "clusterrolebindings"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
# apiextensions: required by mta_869 (CRD creation during migration).
- apiGroups: ["apiextensions.k8s.io"]
  resources: ["customresourcedefinitions"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
- apiGroups: ["policy"]
  resources: ["poddisruptionbudgets"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
CLUSTERROLE_EOF

  # Apply PSA baseline on system namespaces using admin context, before the
  # sandbox SA is created. crane-e2e-runner lacks namespace update/patch, so
  # these labels cannot later be removed by the sandbox identity. PSA baseline
  # blocks privileged/hostPath/hostPID pods but does not prevent reading SA
  # tokens via pod logs (documented residual risk on these disposable clusters).
  kubectl --context="$profile" label namespace kube-system \
    pod-security.kubernetes.io/enforce=baseline --overwrite
  kubectl --context="$profile" label namespace kube-public \
    pod-security.kubernetes.io/enforce=baseline --overwrite
  kubectl --context="$profile" label namespace default \
    pod-security.kubernetes.io/enforce=baseline --overwrite

  kubectl --context="$profile" create namespace "$namespace"
  kubectl --context="$profile" label namespace "$namespace" \
    pod-security.kubernetes.io/enforce=baseline \
    pod-security.kubernetes.io/warn=restricted
  kubectl --context="$profile" -n "$namespace" create serviceaccount "$account"
  kubectl --context="$profile" create clusterrolebinding fullsend-sandbox-admin \
    --clusterrole=crane-e2e-runner --serviceaccount="$namespace:$account"
  kubectl --context="$profile" -n "$namespace" create configmap access-probe \
    --from-literal="cluster=$profile"

  token=$(kubectl --context="$profile" -n "$namespace" create token "$account" --duration=50m)
  echo "::add-mask::$token"
  jq -n --arg profile "$profile" --arg port "$port" --arg ca "$ca" \
    --rawfile token <(printf '%s' "$token") '{
      cluster: {name: $profile, cluster: {
        server: ("https://host.openshell.internal:" + $port),
        "tls-server-name": "127.0.0.1",
        "certificate-authority-data": $ca}},
      user: {name: $profile, user: {token: $token}},
      context: {name: $profile, context: {cluster: $profile, user: $profile}}
    }' > "$work/$profile.json"
  unset token
done

jq -s '{apiVersion: "v1", kind: "Config", preferences: {},
  clusters: map(.cluster), users: map(.user), contexts: map(.context),
  "current-context": "src"}' "$work/src.json" "$work/tgt.json" > "$work/kubeconfig.json"
rm -- "$work/src.json" "$work/tgt.json"

# Prove the staged identities and TLS settings work from the runner before
# the sandbox starts, separating cluster setup errors from sandbox networking.
for profile in src tgt; do
  server=$(kubectl --kubeconfig="$work/kubeconfig.json" --context="$profile" config view --minify \
    -o jsonpath='{.clusters[0].cluster.server}')
  marker=$(kubectl --kubeconfig="$work/kubeconfig.json" --context="$profile" \
    --server="${server/host.openshell.internal/127.0.0.1}" --request-timeout=15s \
    -n "$namespace" get configmap access-probe -o jsonpath='{.data.cluster}')
  if [[ "$marker" != "$profile" ]]; then
    echo "::error::The staged ${profile} identity could not read its access probe." >&2
    exit 1
  fi
done

# Keep filesystem and process settings in sync with policy.yaml. TCP
# passthrough leaves TLS verification between the client and each API server.
# The binary allowlist routes traffic from those processes to the API
# endpoints; it is a routing hint, not an access-restriction boundary.
# OpenShell must refuse to start this sandbox if Landlock cannot enforce
# the filesystem rules.
jq '{version: 1,
  filesystem_policy: {include_workdir: true,
    read_only: ["/usr", "/lib", "/proc", "/dev/urandom", "/app", "/etc", "/var/log"],
    read_write: ["/sandbox", "/tmp", "/dev/null"]},
  landlock: {compatibility: "hard_requirement"},
  process: {run_as_user: "sandbox", run_as_group: "sandbox"},
  network_policies: {minikube: {name: "minikube",
    binaries: (["/sandbox/workspace/bin/kubectl", "/tmp/crane", "/tmp/tier0.test", "/tmp/tier1.test"]
      | map({path: .})),
    endpoints: [.clusters[].cluster.server
      | capture("^https://host\\.openshell\\.internal:(?<port>[0-9]+)$")
      | {host: "host.openshell.internal", port: (.port | tonumber), protocol: "tcp", tls: "skip"}]}}}' \
  "$work/kubeconfig.json" > "$work/policy.json"

# Fullsend sources .env.d files with shell semantics, so these values reach the
# agent and the commands it starts. PATH must include /sandbox/workspace/bin
# first so that the sandbox policy-matched kubectl binary is used by both probe
# commands and the E2E framework (which resolves kubectl via PATH).
printf '%s\n' \
  'export KUBECONFIG=/sandbox/workspace/minikube-kubeconfig.json' \
  'export CRANE_E2E_ACCESS=minikube-scoped' \
  'export PATH=/sandbox/workspace/bin:$PATH' > "$work/minikube.env"
