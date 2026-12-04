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

  # Full-access E2E mode: cluster-admin on a disposable cluster owned by this job.
  kubectl --context="$profile" create namespace "$namespace"
  kubectl --context="$profile" -n "$namespace" create serviceaccount "$account"
  kubectl --context="$profile" create clusterrolebinding fullsend-sandbox-admin \
    --clusterrole=cluster-admin --serviceaccount="$namespace:$account"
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

# Prove the scoped identities and TLS settings work from the runner before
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
# OpenShell must refuse to start this cluster-admin sandbox if Landlock cannot
# enforce the filesystem rules.
jq '{version: 1,
  filesystem_policy: {include_workdir: true,
    read_only: ["/usr", "/lib", "/proc", "/dev/urandom", "/app", "/etc", "/var/log"],
    read_write: ["/sandbox", "/tmp", "/dev/null"]},
  landlock: {compatibility: "hard_requirement"},
  process: {run_as_user: "sandbox", run_as_group: "sandbox"},
  network_policies: {minikube: {name: "minikube",
    binaries: (["/sandbox/workspace/bin/kubectl", "**/crane", "**/tier0.test", "**/tier1.test"]
      | map({path: .})),
    endpoints: [.clusters[].cluster.server
      | capture("^https://host\\.openshell\\.internal:(?<port>[0-9]+)$")
      | {host: "host.openshell.internal", port: (.port | tonumber), protocol: "tcp", tls: "skip"}]}}}' \
  "$work/kubeconfig.json" > "$work/policy.json"

# Fullsend sources .env.d files with shell semantics, so these values reach the
# agent and the commands it starts.
printf '%s\n' \
  'export KUBECONFIG=/sandbox/workspace/minikube-kubeconfig.json' \
  'export CRANE_E2E_ACCESS=minikube-cluster-admin' > "$work/minikube.env"
