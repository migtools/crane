# Fullsend setup and operations

This guide is for maintainers and administrators managing Fullsend
configuration, GitHub App access, inference, and workflow updates. For agent
commands and the GitHub development workflow, see [Using Fullsend](fullsend.md).

Fullsend provides triage, review, code, fix, retro, and prioritize agents for
`migtools/crane`. The workflows pin Fullsend v0.57.1, commit
`d11de3ea0dde5aa652110b6716c19e000c426df7`. Agent sources in
`.fullsend/config.yaml` reference `fullsend-ai/agents` v0.57.1, commit
`ea29de9bb8b1729b04c0597b48a5c7aae62deb71`, with SHA-256 integrity checks.
The code agent uses the local `.fullsend/harness/code-minikube.yaml`, which
composes the pinned fleet code harness through `base:`; see
[live minikube E2E access](#live-minikube-e2e-access).

The configuration uses role-specific models on Google Vertex AI in `global`,
billed to the project in `VERTEX_PROJECT_ID`. Changes take effect after merge
into the branch used by the trusted workflow. See [current status](#current-status)
for the distinction between earlier validated runs and this configuration.

## Runtime and model selection

| Agent | Runtime | Parent model |
| --- | --- | --- |
| triage | Claude Code | Sonnet 4.6, `claude-sonnet-4-6` |
| code | Claude Code | `opus`, resolving to Opus 5.5 with an Opus 4.6 model-not-served fallback |
| fix | Claude Code | Sonnet 4.6, `claude-sonnet-4-6` |
| retro | Claude Code | Sonnet 4.6, `claude-sonnet-4-6` |
| review | pi | `anthropic-vertex/claude-sonnet-4-6` |
| prioritize | pi | `google-vertex/gemini-3.8-flash` |

Review has explicit `agents[].subagents` overrides:

| Personas | Model |
| --- | --- |
| correctness, security, challenger | `anthropic-vertex/claude-opus-5-5` |
| docs-currency, intent-coherence, risk-assessment, style-conventions | `google-vertex/gemini-3.8-flash` |
| cross-repo-contracts | `anthropic-vertex/claude-sonnet-4-6` |
| security-triage | `anthropic-vertex/claude-haiku-4-5` |

Other personas retain their frontmatter models. For example, user-experience
uses the `sonnet` alias when selected. Fullsend v0.57.1 resolves `sonnet` to
Sonnet 5.5, with a Sonnet 4.6 model-not-served fallback. The fleet environment
also pins Claude Code's native Sonnet tier to Sonnet 5.5. This can affect
native children of Claude Code agents; it does not replace the explicit
Sonnet 4.6 parent and pi-persona settings above.

Version 0.57.1 adds per-persona `agents[].subagents` routing for Claude Code
as well. Its supported routes differ from pi; the configured mixed
Claude/Gemini review remains on pi. Pi children default to medium thinking,
while the parent agents inherit the fleet's high effort setting.

The new fleet harnesses pin updated sandbox images containing pi 1.6.0 and
Claude Code 2.1.306. Fullsend still pins OpenShell 0.1.4.

Opus 5.5, Sonnet 4.6, Haiku 4.5, and Sonnet 5.5 have passed standalone Vertex
WIF inference checks in this project. Check their access in the
[project's Model Garden](https://console.cloud.google.com/vertex-ai/model-garden?project=mta-ops-fs-agents)
when changing models. Gemini 3.8 Flash access and the mixed pi review still
need live validation. The existing smoke-test workflow invokes Claude models;
it does not validate Gemini. Explicit model IDs do not have an implicit
fallback. Opus 4.6 is optional for the code parent's alias fallback.

## GitHub identity and inference

The hosted mint at `https://mint.fullsend.sh` issues short-lived GitHub App
tokens. These Apps must be installed in `migtools` with access to `crane`:

| App | Agents |
| --- | --- |
| `fullsend-ai-triage` | triage |
| `fullsend-ai-review` | review |
| `fullsend-ai-coder` | code and fix |
| `fullsend-ai-retro` | retro |
| `fullsend-ai-prioritize` | prioritize |

Inference uses the central ITPC WIF provider from `VERTEX_WIF_PROVIDER` and
a repository-scoped `roles/aiplatform.user` binding in `VERTEX_PROJECT_ID`.
The mint supplies GitHub identity; it does not supply model inference.
Fullsend and the selected runtime derive the Vertex request URL from the project,
location, and model. The project and provider are supplied by the workflows,
with no fixed project ID or provider URL in `.fullsend/config.yaml`.

The workflows expect these Actions repository settings in `migtools/crane`:

| Setting | Storage | Value |
| --- | --- | --- |
| `FULLSEND_MINT_URL` | Variable | `https://mint.fullsend.sh` |
| `FULLSEND_APP_SET` | Variable | `fullsend-ai` |
| `FULLSEND_PER_REPO_INSTALL` | Variable | `true` |
| `FULLSEND_GCP_REGION` | Variable | `global` |
| `FULLSEND_REVIEW_CLIENT_ID` | Variable | `Iv23li1nIorNLIQy6NWK`, public OAuth client ID of the review App |
| `VERTEX_PROJECT_ID` | Variable | The GCP project ID used for inference and billing |
| `VERTEX_WIF_PROVIDER` | Variable | The full central ITPC WIF provider resource name |

Both workflows pass `vars.VERTEX_PROJECT_ID` as `FULLSEND_GCP_PROJECT_ID` and
`vars.VERTEX_WIF_PROVIDER` as `FULLSEND_GCP_WIF_PROVIDER` in the reusable
workflow's `secrets:` block. These names belong to the upstream interface;
the values come from repository variables, and same-named repository secrets
are not used. Authentication exchanges the Actions OIDC token through WIF;
no service-account private key or model-provider API key is needed.
`FULLSEND_GITHUB_RUNNER_SECRETS` and the OTLP header secrets are optional.

Crane maintainers own `.fullsend/config.yaml`, its pinned agent sources, and the
repository-specific workflow guards. Repository administrators maintain App
access and Actions settings. GCP project administrators maintain model access
and IAM. ITPC maintains the central WIF provider.

## User authorization

Fullsend checks the requesting user's effective GitHub repository permissions
through `GET /repos/migtools/crane/collaborators/<username>/permission`.
Permissions granted through organization teams count too.

Triage and review commands require repository triage permission or higher.
Code, fix, retro, and prioritize commands require write permission or higher.
The maintain and admin roles satisfy both requirements. A failed permission
lookup does not grant access.

The configuration does not enable the `owners_file` authorization provider,
so membership in root `OWNERS` alone does not authorize a user. User
authorization is separate from the GitHub App permissions used by agents.

## Agent configuration and routing

All six agents are enabled. Retro and prioritize are request-only, with
explicit `agents[].trigger` expressions matching human `/fs-retro` and
`/fs-prioritize` commands respectively. Retro does not run automatically when
a PR closes or merges. The other agents retain upstream routing and effort
settings, with triage-to-code promotion disabled as described below.
Configuration changes take effect when merged into the branch used by the
trusted workflow.

Review publishes findings at medium severity and above. The
`REVIEW_FINDING_SEVERITY_THRESHOLD` is set to `medium` in both runner and
sandbox environments so analysis and publishing use the same threshold.

### Temporary approval policy

Until Fullsend earns the team's trust, it must not issue formal `APPROVED`
reviews. The review harness explicitly enables risk assessment with
`REVIEW_RISK_ASSESSMENT_ENABLED: "true"` and sets
`REVIEW_RISK_VERDICT_THRESHOLD: "1"` in both runner and sandbox environments.

The pinned upstream risk gate converts every `approve` verdict into a
`comment`, since valid risk scores are 1-5. Missing, invalid, or degraded risk
assessments also withhold approval. The result receives the
`requires-manual-review` label instead of `ready-for-merge`. Negative verdicts
can still submit `REQUEST_CHANGES`.
Risk notices describe the configured threshold, which also blocks low-risk
approvals during this temporary period.

Retire this policy only after the team agrees to trust bot approvals. Remove
the two risk-variable overrides from both environment sections to inherit the
pinned upstream defaults. Risk assessment is enabled and the approval-gating
threshold is 4.
Keep the independent medium finding-severity threshold. Changing this policy
does not dismiss any previously submitted approvals.

### Triage and implementation

Upstream authorization checks apply to every command and event. Triage sets
`TRIAGE_AUTO_CODE: "off"` in both `harness.env.runner` and
`harness.env.sandbox`, disabling its automatic promotion to implementation.
An authorized human can still start code by adding `ready-to-code` to an issue
or posting `/fs-code`. Label routing remains upstream behavior, including its
bot handoff support; this setting disables promotion by triage rather than
blocking all bot-added labels.
The `skip-triage` label suppresses automatic triage; a human `/fs-triage`
request overrides it. Code and fix can create and update PR branches.
`CODE_AUTO_MERGE` retains the upstream default of disabled, and normal branch
rules govern merging. Issue creation targets are restricted to `migtools/crane`.

The v0.57.1 shim uses `pull_request`, not `pull_request_target`. It forwards
issue, issue-comment, same-repository PR, and PR-review events to the pinned
upstream dispatcher. Fork PRs and Dependabot PRs do not receive automatic
review or retro. An authorized `/fs-review` comment requests a review of a
fork PR or a PR whose merge conflict prevents a `pull_request` run.
Workflow jobs run only in `migtools/crane`, matching its authorized WIF
principal.

`.github/workflows/prioritize.yml` is a manual dispatch entry point. It
requires `source_repo` to match the current repository and passes its inputs
to the pinned reusable prioritize workflow.

Prioritize posts RICE scoring as a comment. Optional variable
`FULLSEND_PROJECT_NUMBER` enables updates to an organization Projects V2 board
when the App has access and the expected fields exist. No board is selected
by this installation. Prioritize does not run automatically on issue or PR
changes, and there is no repository-local scheduled prioritization.

### Live minikube E2E access

A maintainer can let the code agent run a focused E2E spec against live
clusters. See [Using Fullsend](fullsend.md#run-an-e2e-spec-on-live-minikube).
Create the `e2e-minikube` repository label before first use.

`.fullsend/harness/code-minikube.yaml` keeps the fleet code harness's image,
model, providers, validation loop, and post-script. It replaces the
pre-script and base policy with local files and adds three optional host
files. Ordinary coder runs never create those files.

`.fullsend/e2e/pre-code.sh` first runs the fleet `scripts/pre-code.sh` from the
`base:` commit after checking its SHA-256. It preserves that script's
failures and skip result. It starts clusters only when all of these hold:

- The event is a newly created issue comment, not a PR comment, from a GitHub
  user rather than a bot. The comment starts with `/fs-code`.
- The issue had `e2e-minikube` when the comment was posted and still has it
  when the GitHub API is rechecked.
- The commenter has write, maintain, or admin access according to the
  collaborator permission endpoint.
- The job runs on a disposable x86-64 GitHub-hosted runner. Otherwise the run
  fails.

The script installs checksum-verified minikube v1.39.0 and kubectl v1.37.0.
It then runs `make setup-minikube-same-network` from the trusted workflow
checkout. Each profile gets 2 CPUs, 4096 MB of memory, and Kubernetes
v1.37.0, without OLM or extra users.
`.fullsend/e2e/stage-access.sh` then creates the `crane-e2e-runner` ClusterRole
and the `fullsend-sandbox` service account in the `fullsend-e2e` namespace of
each cluster, and binds the account to that ClusterRole. It requests a
50-minute token for each cluster and writes these files to
`$RUNNER_TEMP/crane-e2e`:

- a kubeconfig whose `src` and `tgt` servers are
  `https://host.openshell.internal:<port>`, with the embedded cluster CA and
  `tls-server-name: 127.0.0.1`;
- the checked kubectl binary;
- an environment file setting `KUBECONFIG` and `CRANE_E2E_ACCESS`;
- a sandbox policy.

The runner's minikube admin credentials stay on the runner. Both identities
are checked from the runner before the sandbox starts.

The generated policy replaces the runner's copy of `.fullsend/e2e/policy.yaml`.
It keeps the fleet filesystem and process settings and sets Landlock to
`hard_requirement`. It allows TCP passthrough only to the two API ports, and
only for `/sandbox/workspace/bin/kubectl`, `/tmp/crane`, `/tmp/tier0.test`,
and `/tmp/tier1.test`. Provider profiles still supply GitHub, inference,
and package-registry access. Clusters and tokens end with the job. Tokens can
expire before a long run or its validation retry finishes.

Review changes to `.fullsend/harness/`, `.fullsend/e2e/`, and
`.fullsend/config.yaml` as carefully as workflow changes. They control code
that runs on the runner and the access granted to the sandbox. Keep both
scripts executable.

## Current status

| Capability | Status |
| --- | --- |
| GitHub Actions OIDC authentication through ITPC WIF | Working |
| Vertex inference in `global` with Opus 5.5, Sonnet 4.6, Haiku 4.5, and Sonnet 5.5 | Working |
| Earlier v0.57.0 Claude triage, code, review, and GitHub token minting | Verified in November 23 agent runs |
| v0.57.1 role-specific configuration, including pi review and prioritize | Requires validation after deployment |
| Gemini 3.8 Flash inference and mixed-model pi delegation | Not yet verified |
| Credential refresh during long-running agent sessions | Not yet verified |

The earlier [review run](https://github.com/migtools/crane/actions/runs/45211618845)
and [code run](https://github.com/migtools/crane/actions/runs/45210107091)
used the previous Claude-only configuration. They do not validate the new
runtime and model assignments.

Use the [Vertex WIF smoke test](vertex-wif-smoke-test.md) to check model
availability for Claude and cloud authentication. Fullsend execution,
Gemini access, mixed-model delegation, and credential refresh require
appropriate live checks.

## Operations and updates

Set `kill_switch: true` in `.fullsend/config.yaml` to stop agent dispatch.
Disabling the `fullsend` and `Prioritize` workflows stops new workflow runs;
cancel already active runs separately when needed.

On upgrade, refresh the complete shim and thin caller from the matching
Fullsend scaffold, then retain the `migtools/crane` job guards, `VERTEX_*`
variable mappings, and selected secret forwarding. Update workflow commit
pins and all six fleet harness commit/integrity pins together. For code, update
`base:` in `.fullsend/harness/code-minikube.yaml`, the fleet pre-script commit
and SHA-256 in `.fullsend/e2e/pre-code.sh`, and the settings copied from the
fleet `policies/base.yaml` into `.fullsend/e2e/policy.yaml` and
`.fullsend/e2e/stage-access.sh`. Inspect upstream
model aliases, persona frontmatter, and the fleet Vertex environment for changes
to the required model access, then run lint and actionlint.
The inherited fleet harnesses already pin their sandbox images by digest.

The v0.57.1 event shim, manual prioritize caller, and their reusable workflow
interfaces are unchanged from v0.57.0. This upgrade changes their commit pins
and all six harness URLs and integrity hashes. The new harnesses supply the
updated sandbox image digests; there is no separate image pin in Crane.
The existing GitHub Apps, repository variables, and WIF provider remain the
installation inputs.

Check configuration changes from the repository root with Fullsend v0.57.1
and actionlint:

```bash
fullsend lint --forge github
actionlint .github/workflows/fullsend.yaml .github/workflows/prioritize.yml .github/workflows/vertex-wif-smoke-test.yml
git diff --check
```

Lint resolves the six pinned harnesses and their dependencies. It may report
deprecations from upstream harnesses; inspect their origins before changing
repository configuration.

Release notes: [Fullsend v0.57.1](https://github.com/fullsend-ai/fullsend/releases/tag/v0.57.1)
and [fleet agents v0.57.1](https://github.com/fullsend-ai/agents/releases/tag/v0.57.1).

For deployment plans, test results, and pilot findings, see the
[Fullsend deployment and testing notes](https://github.com/aufi/move-crane/tree/main/fullsend-ai).
