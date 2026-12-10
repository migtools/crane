---
name: crane-e2e-tests
description: Create, review, or debug Crane E2E tests and CI, including migration scenarios, admin/non-admin runners, direct/indirect PVC transfers, synthetic OpenShift exports, plugin builds, live minikube runs from a Fullsend sandbox, and skipped-test diagnosis.
---

# Crane E2E tests

Apply these repository-specific rules when working on `e2e-tests/` or its CI.
Use `AGENTS.md` and `docs/development/testing.md` for shared verification
commands, and `e2e-tests/README.md` for suite flags and live-test prerequisites.

## Locate the scenario and execution path

Read the nearest scenario and the framework code that supplies its behavior:

| Concern | Source |
| --- | --- |
| Scenario runners and temporary artifact paths | `e2e-tests/framework/scenario.go` |
| Pipeline setup, rendering, and target apply | `e2e-tests/framework/pipeline.go` |
| App commands and Python virtualenv environment | `e2e-tests/framework/app.go` |
| Admin/non-admin namespace setup | `e2e-tests/framework/rbac.go` |
| Transfer mode and inherited suite options | `e2e-tests/framework/crane.go` |

Keep scenarios in the existing tier packages with matching Ginkgo labels.
Discover all `e2e_suite_test.go` files when changing shared flags; updating one
tier bootstrap does not update the others.

## Choose the source and target boundary

Before writing or changing a scenario, identify the supported source-to-target
pairs it should cover: Kubernetes to Kubernetes, Kubernetes to OpenShift,
OpenShift to Kubernetes, or OpenShift to OpenShift. Check the prerequisites on
each side independently:

- Check the source APIs needed for export and the target APIs and admission
  policies needed to run the workload. Account for OpenShift SCC and namespace
  UID/GID allocation where they affect admission.
- Select a reachable transfer endpoint for the target platform. Use a Route
  only where the target supports it. For nginx ingress, check the controller's
  reachable address and any required TLS passthrough.
- Map source StorageClasses to suitable target classes and check that target
  PVCs bind and can be mounted. Check the intended admin or namespace-admin
  permissions separately on each cluster.

When both clusters support the required APIs, use `NewMigrationScenario`,
`PrepareSourceApp`, `RunCranePipelineWithChecks`, and the appropriate target
apply helper from `pipeline.go`.

For an OpenShift-only source API unavailable on CI minikube, create a realistic
synthetic export below `paths.ExportDir`. Run `CraneRunner.Transform` and
`CraneRunner.Apply`, inspect `output.yaml`, and apply the result to the target.
This tests conversion and target acceptance without a live OpenShift source.
Record it as synthetic coverage, separate from a live platform pair.

Installing a substitute CRD merely to create an OpenShift built-in input does
not reproduce OpenShift defaulting or admission. Minikube results do not cover
SCC behavior, Routes, or downstream plugin packaging. Use
`KubectlRunner.IsOpenShift()` where assertions depend on the platform and
report any required OpenShift execution separately.

## Test the documented migration path

Use the Crane commands, plugins, and configuration that users are expected to
use. If the target needs a transformation, apply it through built-in Crane
behavior, a documented plugin, or documented transform configuration. Do not
patch rendered manifests, cluster resources, or transfer endpoints in the test
to bypass an incompatibility. If there is no documented migration path, report
the target admission or validation failure.

For a platform-specific transformation, assert the rendered change and verify
the expected behavior on the target. In PVC migration scenarios, verify the
transferred data before starting the target application, then verify that the
running application can use the data. A successful rsync exit alone does not
verify a migration. Keep core assertions shared across platform pairs.

## Select credentials and transfer mode explicitly

- For namespace-admin scenarios, use `SetupActiveKubectlRunners` and register
  its cleanup. It honors `config.RunAs`; calling
  `SetupNamespaceAdminUsersForScenario` directly bypasses the admin override.
- `NewMigrationScenario` maps its `NonAdmin` fields to admin contexts when
  `--run-as=admin` is set. An early `Skip` based on missing raw non-admin
  contexts defeats this behavior. These patterns are checked by
  `.github/workflows/test-compliance.yml`.
- `TransferPVCWithOutput` inherits `config.CloudStorage` when the per-call value
  is empty. A direct-only scenario, such as rsync checksum verification, must
  set `DisableCloudStorage: true` and leave `CloudStorage` empty. That switch
  blocks inheritance; it does not clear an explicitly supplied storage value.
- For indirect scenarios, identify the effective cloud storage and rclone
  configuration. An empty per-call option can still inherit a suite setting.

## Use the existing artifact and app helpers

Create paths with `NewScenarioPaths` and set `runner.WorkDir = paths.TempDir`.
CI uses parallel Ginkgo processes, so isolate namespaces and writable artifacts
between specs. Register cleanup as each resource is allocated.

Keep `K8sDeployApp` for `k8sdeploy deploy`, `validate`, and `remove`. When given
an executable path, it adds that directory to `PATH`, preserving access to
`ansible-playbook` in the same virtualenv.

Package-private helpers can be shared within a suite package. Put reusable
suite helpers in a dedicated helper file; keep spec-specific values near the
spec. Use `framework/` for cluster operations shared across suites and `utils/`
for shared fixture or semantic-comparison code.

Decode rendered resources to check GVK, identity, converted fields, warnings,
and source-resource removal. When output retention or whiteout behavior
changes, update the relevant golden fixtures and existing absence assertions.

## Observe transient resources without cleanup races

- When creation and deletion are both part of the contract, observe each and
  assert the final absence of temporary Secrets, Pods, and transfer helpers.
- Independently deleted resources may never coexist in one polling attempt.
  Retain per-resource observations across attempts, or synchronize observation
  before cleanup, instead of requiring simultaneous presence.
- A PVC may be referenced by Pending or initializing Pods. Match the product's
  applicable non-terminal Pod rule rather than checking only `Running` Pods.
- Use `Eventually` for asynchronous state transitions, including final deletion.

## Carry dependencies through every applicable CI path

Inspect `e2e-pr-tester.yaml` and `e2e-indirect-pr-tester.yaml` under
`.github/workflows/`, plus `.github/actions/run-crane-e2e-tier/action.yml`.
Full, focused, and indirect jobs may set up and launch tests independently.

For plugin scenarios, reuse `.github/actions/build-openshift-plugin/action.yml`
where applicable and select the required plugin revision. Pass its output via
`--plugin-dir`, `config.PluginDir`, and `TransformOptions.PluginDir`. A change
in the composite action alone does not update every focused job. Distinguish
the CI build from registry-installed or downstream-bundled plugins.
Pin an unmerged plugin build to its commit and record that revision.

A local plugin test may skip with a clear reason when its required flag is
absent. CI intended to cover it must supply that dependency and select the spec.

## Live minikube clusters in a Fullsend sandbox

A writer's `/fs-code` comment on an issue labeled `e2e-minikube` starts
disposable `src` and `tgt` minikube profiles in the coder job. The sandbox
then has `CRANE_E2E_ACCESS=minikube-scoped`, a `KUBECONFIG` with `src` and
`tgt` contexts, and `kubectl` in `/sandbox/workspace/bin`. Each context holds
a scoped token (bound to the `crane-e2e-runner` ClusterRole), valid for about
50 minutes from job setup. Check both APIs early, before editing:

```bash
kubectl --context=src -n fullsend-e2e --request-timeout=15s get configmap access-probe -o jsonpath='{.data.cluster}{"\n"}'
kubectl --context=tgt -n fullsend-e2e --request-timeout=15s get configmap access-probe -o jsonpath='{.data.cluster}{"\n"}'
```

Each command should print its own context name. Treat timeouts, TLS errors,
`Unauthorized`, and `Forbidden` as distinct results. A failed request does not
prove that a resource is absent. Do not print the kubeconfig or its tokens.

- Always pass `--context=src` or `--context=tgt`. Leave `fullsend-e2e` to the
  workflow's identities and probes. Create fixtures in fresh namespaces and
  delete them before you finish, so later iterations start clean.
- The sandbox policy allows only `/sandbox/workspace/bin/kubectl`, `/tmp/crane`,
  `/tmp/tier0.test`, and `/tmp/tier1.test` to reach the APIs. Build the binaries
  to those exact paths before running specs (see the command below).
- `k8sdeploy`, plugins, cloud storage, and separate non-admin contexts are not
  provisioned. The `k8sdeploy` binary is required by most tier0 and tier1
  migration specs that call `PrepareSourceApp` / `srcApp.Deploy()`
  (framework/app.go lines 40–51); since it is absent and not on the network
  policy allowlist, failures attributable to `k8sdeploy` binary resolution
  (e.g., `exec: "k8sdeploy": executable file not found in $PATH`) are
  infrastructure limitations, not test failures. Any migration-step failure
  that occurs after `PrepareSourceApp` returns without a k8sdeploy error is a
  test failure and must be reported as such. Live sandbox runs always use
  `--run-as=admin` (see the command below), which maps non-admin scenario
  fields to the admin contexts. Specs that require real RBAC separation between
  admin and non-admin identities, or that need `bind` / `escalate` verbs
  (e.g. mta_812), are also infrastructure gaps. Report all such limitations.

Build the candidate checkout, compile the test binary to its exact allowlisted
path, then run the focused spec. Set the tier package, focus, and flags for
the actual spec. Omit `--target-context` for a source-only spec:

```bash
go build -o /tmp/crane .
go test -c ./e2e-tests/tests/tier0 -o /tmp/tier0.test
/tmp/tier0.test -test.v -test.run '^TestE2E$' \
  --ginkgo.focus='<unique spec description>' --ginkgo.fail-on-empty \
  --crane-bin=/tmp/crane --source-context=src --target-context=tgt \
  --run-as=admin --verbose-logs
```

In the `## Test plan` of `pr_body`, record the tested commit, the exact
command, and the Ginkgo summary: specs that ran, passed, failed, and were
skipped. Report a dependency download or compile failure separately from a
test failure, and report infrastructure failures as such. A green Fullsend
job, a compile-only check, or an empty selection does not show that the live
spec passed. Existing PR E2E checks remain the merge gate.

If `CRANE_E2E_ACCESS` is unset, do not look for another kubeconfig or assume
that clusters from an earlier job still exist. Follow the next section.

## When live clusters are unavailable

Run the available cluster-free checks and record their results in the test plan.

### Before publication with `/fs-code`

The agent works in a sandbox. Fullsend's publication script pushes the branch
and opens the PR after the agent exits. Do not push the branch, open a PR, or
wait for PR CI from the `/fs-code` run.

Before exiting, write the `## Test plan` section in the Markdown `pr_body`
field of `$FULLSEND_OUTPUT_DIR/agent-result.json`. Fullsend's publication script
uses `pr_body` as the PR description. List each local check and whether it
passed or failed.
Name the exact Ginkgo spec and suite file that PR CI should select, the required
source and target platforms, and the transfer mode (direct or indirect, if
applicable). State explicitly if live E2E validation did not run.

### On an existing PR

Use the relevant E2E jobs for the current PR revision. Wait for those jobs to
finish if they are running. Use `gh` to inspect check results, failed-job
logs, test reports, artifacts, and review feedback. Check the named spec's
result in the Ginkgo report or output and verify the actual platform pair and
transfer mode against the job configuration and logs. A green job with a
skipped or unselected spec does not count. Investigate failures and review
findings against the current code, and check the next run after any fixes.
Preserve the scenario's intended assertions and required coverage.

Update the PR test plan with run links and actual outcomes. Distinguish test
defects from infrastructure failures or unrelated failures. If CI cannot run
or required platform coverage is unavailable, report that blocker and leave
the affected scenario's live validation explicitly incomplete.

## Establish what actually ran

Use the shared checks in `docs/development/testing.md` and the focused Ginkgo
command in `docs/development/crane-e2e-skill.md#verification-commands`. Keep
build/unit results, suite compilation, and live execution separate.

For live validation, inspect the Ginkgo output or test report for the intended
spec, a non-zero executed-spec count, and its passed/failed/skipped result.
A green job that selected zero specs or skipped the requested scenario does
not validate it. Run each applicable platform pair where live clusters are
available. In the PR test plan, report the exact source and target platforms,
command, admin/non-admin and direct/indirect modes, and endpoint type, plugin
revision, and transform configuration where relevant. List any applicable
pairs or specs that did not run and explain why.
