#!/usr/bin/env bash
# Runner-side pre-script for .fullsend/harness/code-minikube.yaml.
#
# Every coder run first executes the pinned fleet pre-script. Only a
# maintainer-requested live E2E run then starts disposable src and tgt
# minikube profiles on this GitHub-hosted runner and stages short-lived
# sandbox access to both API servers. All other runs keep the fleet behavior.
#
# Live E2E runs require all of the following:
#   - a newly created issue comment, not a PR comment, whose first command is
#     /fs-code and whose author is a GitHub user, not a bot;
#   - the e2e-minikube label on the issue in the event payload and on GitHub;
#   - repository write access or higher for the commenter;
#   - a disposable x86-64 GitHub-hosted runner.
set -euo pipefail
umask 077

e2e_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

# Keep this pin on the commit used by base: in harness/code-minikube.yaml.
fleet_ref=ea29de9bb8b1729b04c0597b48a5c7aae62deb71
fleet_sha256=cb9fcec5ca9b3c7e2004aaeb24b4453e2435e094da4c801c851ef29604495278
curl -fsSL --retry 3 --max-time 60 \
  "https://raw.githubusercontent.com/fullsend-ai/agents/${fleet_ref}/scripts/pre-code.sh" \
  -o "$scratch/fleet-pre-code.sh"
if ! printf '%s  %s\n' "$fleet_sha256" "$scratch/fleet-pre-code.sh" | sha256sum --check --status; then
  echo "::error::Fleet pre-code.sh at ${fleet_ref} does not match the pinned SHA-256." >&2
  exit 1
fi
# set -e preserves nonzero exits, including the neutral-skip exit code 78.
bash "$scratch/fleet-pre-code.sh"
if [[ -n "${FULLSEND_PRESCRIPT_OUTPUT:-}" && -f "$FULLSEND_PRESCRIPT_OUTPUT" ]] \
  && grep -qx 'skipped=true' "$FULLSEND_PRESCRIPT_OUTPUT"; then
  exit 0
fi

label=e2e-minikube
[[ "${GITHUB_ACTIONS:-}" == true && "${GITHUB_EVENT_NAME:-}" == issue_comment ]] || exit 0
if ! jq -e --arg label "$label" '
  .action == "created"
  and .issue.pull_request == null
  and .comment.user.type == "User"
  and (.comment.body | test("^/fs-code(\\s|$)"))
  and any(.issue.labels[]?; .name == $label)
' "${GITHUB_EVENT_PATH:?}" >/dev/null; then
  exit 0
fi

repo=$(jq -er '.repository.full_name' "$GITHUB_EVENT_PATH")
actor=$(jq -er '.comment.user.login' "$GITHUB_EVENT_PATH")
issue=$(jq -er '.issue.number' "$GITHUB_EVENT_PATH")
if [[ "$repo" != "${GITHUB_REPOSITORY:-}" || ! "$actor" =~ ^[A-Za-z0-9-]+$ || ! "$issue" =~ ^[1-9][0-9]*$ ]]; then
  echo "::error::Unexpected repository, commenter, or issue in the event payload." >&2
  exit 1
fi

# The legacy .permission field reports maintain as write.
permission=$(gh api "repos/${repo}/collaborators/${actor}/permission" --jq '.permission')
case "$permission" in
  admin | maintain | write) ;;
  *)
    echo "Skipping minikube: ${actor} does not have write access to ${repo}."
    exit 0
    ;;
esac
# Recheck the label in case it was removed after the comment was posted.
if ! gh api "repos/${repo}/issues/${issue}/labels" --paginate --jq '.[].name' | grep -qx "$label"; then
  echo "Skipping minikube: issue #${issue} no longer has the ${label} label."
  exit 0
fi

if [[ "${RUNNER_ENVIRONMENT:-}" != github-hosted || "$(uname -m)" != x86_64 ]]; then
  echo "::error::The ${label} label requires a disposable x86-64 GitHub-hosted runner." >&2
  exit 1
fi
echo "Starting minikube src and tgt for ${actor}'s /fs-code request on issue #${issue}."

download_tool() {
  local name=$1 url=$2 digest=$3
  curl -fsSL --retry 3 --max-time 120 "$url" -o "$scratch/$name"
  if ! printf '%s  %s\n' "$digest" "$scratch/$name" | sha256sum --check --status; then
    echo "::error::Downloaded ${name} does not match the pinned SHA-256." >&2
    exit 1
  fi
  chmod 755 "$scratch/$name"
}
download_tool minikube \
  https://storage.googleapis.com/minikube/releases/v1.39.0/minikube-linux-amd64 \
  b738496da01be06bbaf80c688f57ce25acd3849fbb518155f3a88e03ef555aa4
download_tool kubectl \
  https://dl.k8s.io/release/v1.37.0/bin/linux/amd64/kubectl \
  6129359f4e1f3848a5572ccb0b26cf28b8ca08cef38c95a765b2f64a2c961a2f
export PATH="$scratch:$PATH"

# Use the trusted default-branch checkout of this repository, not the
# target-repo checkout that the agent can modify.
(
  cd -- "${GITHUB_WORKSPACE:?}"
  ENABLE_OLM=false CREATE_USERS=false MINIKUBE_DRIVER=docker \
    MINIKUBE_CPUS=2 MINIKUBE_MEMORY=4096 \
    SRC_K8S_VERSION=v1.37.0 TGT_K8S_VERSION=v1.37.0 \
    make setup-minikube-same-network
)

stage_dir="${RUNNER_TEMP:?}/crane-e2e"
bash "$e2e_dir/stage-access.sh" "$stage_dir"
# fullsend run reads the harness policy when it creates the sandbox, after
# this script returns. Replace only this runner's copy of the base policy.
cp -- "$stage_dir/policy.json" "$e2e_dir/policy.yaml"
echo "Minikube src and tgt are ready for the Fullsend sandbox."
