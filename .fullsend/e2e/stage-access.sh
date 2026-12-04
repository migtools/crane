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
  # scale subresources, CRDs, HPAs, namespaced RBAC) while excluding
  # escalation verbs (escalate, bind, impersonate), direct-host subresources
  # (nodes/proxy, services/proxy), PersistentVolume write (removed to block
  # hostPath PV attacks), and ClusterRole/ClusterRoleBinding write (removed
  # to prevent binding a second identity to crane-e2e-runner, which would
  # bypass VAPs that match on the sandbox SA username).
  # namespaces get only create/delete (no update/patch) so PSA labels on
  # existing namespaces cannot be removed by the sandbox identity.
  # Four ValidatingAdmissionPolicies (applied below, using admin context,
  # before the sandbox SA token is issued) enforce cluster-level security
  # invariants that RBAC alone cannot express:
  # 1. The sandbox SA cannot exec/attach/portforward into pods in kube-system,
  #    kube-public, or default, closing the kube-proxy exec escape path.
  # 2. No requestor (including system controllers) can create privileged,
  #    hostPID, hostNetwork, hostIPC, or hostPath pods cluster-wide. This
  #    policy has no identity matchCondition so controller-created pods from
  #    sandbox-owned Deployments, Jobs, etc. are also blocked.
  # 3. The sandbox SA cannot create kubernetes.io/service-account-token Secrets
  #    or pods with non-default serviceAccountName in system namespaces,
  #    blocking direct SA-token-harvesting escalation.
  # 4. The sandbox SA cannot create workload resources (Deployments, Jobs,
  #    DaemonSets, StatefulSets, CronJobs) in system namespaces, preventing
  #    indirect controller-managed pod creation that could expose privileged
  #    SA tokens via pod logs.
  # Cluster-wide secrets access is preserved for crane migration semantics.
  # Docker NAT residual: pods created by the sandbox in test namespaces have
  # unrestricted outbound access via the minikube Docker NAT; minikube's
  # default Docker driver does not use a CNI that enforces NetworkPolicy
  # egress. This risk is accepted on these disposable single-job clusters.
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
              "persistentvolumeclaims",
              "serviceaccounts", "resourcequotas", "limitranges",
              "replicationcontrollers", "events", "podtemplates"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"]
# persistentvolumes: read-only to prevent hostPath PV creation that could
# mount the host filesystem into a sandbox pod.
- apiGroups: [""]
  resources: ["persistentvolumes"]
  verbs: ["get", "list", "watch"]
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
  resources: ["roles", "rolebindings"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
# clusterroles/clusterrolebindings: read-only. Write access would allow the
# sandbox to bind a second identity to crane-e2e-runner, circumventing VAPs
# that match only on the sandbox SA username. Specs requiring ClusterRole
# creation during migration are infrastructure gaps, not product failures.
- apiGroups: ["rbac.authorization.k8s.io"]
  resources: ["clusterroles", "clusterrolebindings"]
  verbs: ["get", "list", "watch"]
# apiextensions: required by mta_869 (CRD creation during migration).
- apiGroups: ["apiextensions.k8s.io"]
  resources: ["customresourcedefinitions"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
- apiGroups: ["policy"]
  resources: ["poddisruptionbudgets"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
# discovery: endpointslices discovered by crane export; read-only cluster-wide.
- apiGroups: ["discovery.k8s.io"]
  resources: ["endpointslices"]
  verbs: ["get", "list", "watch"]
# coordination: leases discovered by crane export; read-only cluster-wide.
- apiGroups: ["coordination.k8s.io"]
  resources: ["leases"]
  verbs: ["get", "list", "watch"]
# events.k8s.io: distinct from core events; discovered by crane export.
- apiGroups: ["events.k8s.io"]
  resources: ["events"]
  verbs: ["get", "list", "watch"]
# storage: csistoragecapacities discovered by crane export; read-only.
- apiGroups: ["storage.k8s.io"]
  resources: ["csistoragecapacities"]
  verbs: ["get", "list", "watch"]
CLUSTERROLE_EOF

  # Apply ValidatingAdmissionPolicies (VAPs) using admin context, before the
  # sandbox SA is created. The sandbox SA has no permissions on
  # admissionregistration.k8s.io, so it cannot modify or delete these policies.
  # matchConditions restrict each VAP to the sandbox SA identity only, leaving
  # admin and system components unaffected.
  kubectl --context="$profile" apply -f - <<'VAP_EOF'
# VAP 1: Block exec/attach/portforward to system namespaces by sandbox SA.
# The binding's namespaceSelector restricts enforcement to kube-system,
# kube-public, and default; the matchCondition targets the sandbox SA only.
# This closes the kube-proxy exec escape path without removing pods/exec
# from the ClusterRole (test specs still exec in their own namespaces).
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: fullsend-sandbox-deny-system-exec
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
    - apiGroups: [""]
      apiVersions: ["v1"]
      operations: ["CONNECT"]
      resources: ["pods/exec", "pods/attach", "pods/portforward"]
  matchConditions:
  - name: is-sandbox-identity
    expression: >
      request.userInfo.username ==
      "system:serviceaccount:fullsend-e2e:fullsend-sandbox"
  validations:
  - expression: "false"
    message: >
      fullsend-sandbox may not exec/attach/portforward into pods in
      kube-system, kube-public, or default namespaces.
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: fullsend-sandbox-deny-system-exec-binding
spec:
  policyName: fullsend-sandbox-deny-system-exec
  validationActions: [Deny]
  matchResources:
    namespaceSelector:
      matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: ["kube-system", "kube-public", "default"]
---
# VAP 2: Block privileged/hostPath/hostPID/hostNetwork/hostIPC pods cluster-wide.
# No identity matchCondition: applies to all requestors including system
# controllers, so controller-created pods from sandbox-owned Deployments,
# Jobs, DaemonSets, etc. are also blocked regardless of which namespace
# the sandbox creates them in.
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: fullsend-sandbox-deny-privileged-pods
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
    - apiGroups: [""]
      apiVersions: ["v1"]
      operations: ["CREATE", "UPDATE"]
      resources: ["pods"]
  validations:
  - expression: "!has(object.spec.hostPID) || !object.spec.hostPID"
    message: "hostPID is not allowed for sandbox-created pods"
  - expression: "!has(object.spec.hostNetwork) || !object.spec.hostNetwork"
    message: "hostNetwork is not allowed for sandbox-created pods"
  - expression: "!has(object.spec.hostIPC) || !object.spec.hostIPC"
    message: "hostIPC is not allowed for sandbox-created pods"
  - expression: >
      object.spec.containers.all(c,
        !has(c.securityContext) ||
        !has(c.securityContext.privileged) ||
        !c.securityContext.privileged
      )
    message: "privileged containers are not allowed for sandbox-created pods"
  - expression: >
      !has(object.spec.initContainers) ||
      object.spec.initContainers.all(c,
        !has(c.securityContext) ||
        !has(c.securityContext.privileged) ||
        !c.securityContext.privileged
      )
    message: "privileged init containers are not allowed for sandbox-created pods"
  - expression: >
      !has(object.spec.volumes) ||
      object.spec.volumes.all(v, !has(v.hostPath))
    message: "hostPath volumes are not allowed for sandbox-created pods"
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: fullsend-sandbox-deny-privileged-pods-binding
spec:
  policyName: fullsend-sandbox-deny-privileged-pods
  validationActions: [Deny]
---
# VAP 3a: Block kubernetes.io/service-account-token Secrets by sandbox SA.
# Without this, the sandbox could annotate a Secret to reference a kube-system
# controller SA and cause the token controller to populate a privileged token.
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: fullsend-sandbox-deny-sa-token-secrets
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
    - apiGroups: [""]
      apiVersions: ["v1"]
      operations: ["CREATE"]
      resources: ["secrets"]
  matchConditions:
  - name: is-sandbox-identity
    expression: >
      request.userInfo.username ==
      "system:serviceaccount:fullsend-e2e:fullsend-sandbox"
  validations:
  - expression: >
      !has(object.type) ||
      object.type != "kubernetes.io/service-account-token"
    message: >
      fullsend-sandbox may not create kubernetes.io/service-account-token Secrets;
      use short-lived tokens via TokenRequest instead.
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: fullsend-sandbox-deny-sa-token-secrets-binding
spec:
  policyName: fullsend-sandbox-deny-sa-token-secrets
  validationActions: [Deny]
---
# VAP 3b: Block pods with non-default serviceAccountName in system namespaces
# by sandbox SA. This prevents creating pods that mount privileged controller
# SA tokens (e.g., clusterrole-aggregation-controller) via pod log reads.
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: fullsend-sandbox-deny-sys-ns-sa-pods
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
    - apiGroups: [""]
      apiVersions: ["v1"]
      operations: ["CREATE"]
      resources: ["pods"]
  matchConditions:
  - name: is-sandbox-identity
    expression: >
      request.userInfo.username ==
      "system:serviceaccount:fullsend-e2e:fullsend-sandbox"
  validations:
  - expression: >
      !has(object.spec.serviceAccountName) ||
      object.spec.serviceAccountName == "" ||
      object.spec.serviceAccountName == "default"
    message: >
      fullsend-sandbox may not create pods with a non-default serviceAccountName
      in system namespaces; this prevents privileged SA token injection.
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: fullsend-sandbox-deny-sys-ns-sa-pods-binding
spec:
  policyName: fullsend-sandbox-deny-sys-ns-sa-pods
  validationActions: [Deny]
  matchResources:
    namespaceSelector:
      matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: ["kube-system", "kube-public", "default"]
---
# VAP 4: Block sandbox SA workload CREATE in system namespaces.
# A sandbox-owned Deployment or Job in kube-system causes the controller to
# create a pod that inherits a privileged namespace SA, exposing its token
# via pods/log. The namespaceSelector limits enforcement to system namespaces;
# the matchCondition targets the sandbox SA only so system controllers are
# unaffected. VAP 2 (no matchCondition) further blocks privileged pods from
# any such controller-created workload.
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: fullsend-sandbox-deny-sys-ns-workloads
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
    - apiGroups: ["apps"]
      apiVersions: ["v1"]
      operations: ["CREATE"]
      resources: ["deployments", "replicasets", "statefulsets", "daemonsets"]
    - apiGroups: ["batch"]
      apiVersions: ["v1"]
      operations: ["CREATE"]
      resources: ["jobs", "cronjobs"]
  matchConditions:
  - name: is-sandbox-identity
    expression: >
      request.userInfo.username ==
      "system:serviceaccount:fullsend-e2e:fullsend-sandbox"
  validations:
  - expression: "false"
    message: >
      fullsend-sandbox may not create workload resources in system namespaces;
      use test-specific namespaces for all workloads.
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: fullsend-sandbox-deny-sys-ns-workloads-binding
spec:
  policyName: fullsend-sandbox-deny-sys-ns-workloads
  validationActions: [Deny]
  matchResources:
    namespaceSelector:
      matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: ["kube-system", "kube-public", "default"]
VAP_EOF

  # Apply PSA baseline on system namespaces using admin context, before the
  # sandbox SA is created. crane-e2e-runner lacks namespace update/patch, so
  # these labels cannot later be removed by the sandbox identity. These labels
  # provide defense-in-depth for system namespaces; VAP 2 (no matchCondition)
  # blocks privileged pods cluster-wide for all requestors, covering new
  # namespaces the sandbox creates as well.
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

  # Apply a default-deny egress NetworkPolicy in the fullsend-e2e namespace.
  # This policy is a no-op without a CNI that enforces NetworkPolicy egress;
  # minikube's default Docker driver does not use such a CNI. Docker NAT
  # residual egress from pods is an accepted risk on these disposable clusters.
  # This policy covers only fullsend-e2e; pods in test-specific namespaces
  # created by the sandbox are not covered (see accepted-risk note above).
  kubectl --context="$profile" -n "$namespace" apply -f - <<'NETPOL_EOF'
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: fullsend-e2e-deny-external-egress
spec:
  podSelector: {}
  policyTypes:
  - Egress
  egress:
  # Allow DNS resolution to kube-dns in kube-system.
  - to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: kube-system
      podSelector:
        matchLabels:
          k8s-app: kube-dns
    ports:
    - protocol: UDP
      port: 53
    - protocol: TCP
      port: 53
  # Allow intra-cluster pod/service traffic via private RFC1918 ranges.
  # Kubernetes pod CIDR (10.244.0.0/16) and service CIDR (10.96.0.0/12)
  # fall within these ranges in minikube with the Docker driver.
  - to:
    - ipBlock:
        cidr: 10.0.0.0/8
  - to:
    - ipBlock:
        cidr: 172.16.0.0/12
  - to:
    - ipBlock:
        cidr: 192.168.0.0/16
NETPOL_EOF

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
