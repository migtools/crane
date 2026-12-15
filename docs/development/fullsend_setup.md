# Fullsend setup and operations

This guide is for maintainers and administrators managing Fullsend
configuration, GitHub App access, inference, and workflow updates. For agent
commands and the GitHub development workflow, see [Using Fullsend](fullsend.md).

Fullsend provides triage, review, code, fix, retro, and prioritize agents for
`migtools/crane`. The workflows pin Fullsend v0.59.0, commit
`e52203228ec2d34aa58ca3b2a60727a29f74e981`. Agent sources in
`.fullsend/config.yaml` reference `fullsend-ai/agents` v0.59.0, commit
`0dd8e37b7d97dad1fb011c045fcbddfbe063f36d`, with SHA-256 integrity checks.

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
uses the `sonnet` alias when selected. Pi resolves `sonnet` to
Sonnet 5.5, with a Sonnet 4.6 model-not-served fallback. The fleet environment
also pins Claude Code's native Sonnet tier to Sonnet 5.5. This can affect
native children of Claude Code agents; it does not replace the explicit
Sonnet 4.6 parent and pi-persona settings above.

Claude Code also supports per-persona `agents[].subagents` routing.
Its supported routes differ from pi; the configured mixed
Claude/Gemini review remains on pi. Pi children default to medium thinking,
while the parent agents inherit the fleet's high effort setting.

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

Fullsend v0.59.0 requests `contents: write` for the review App to resolve
review threads. An organization administrator must accept the App permission
update for thread resolution to work. Reviews can still run with read access.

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
rules govern merging. `tracker.github.allowed_targets.orgs` allows issue
creation across `migtools`. The agent's GitHub App also needs access to the
target repository and permission to create issues there.

The Crane shim uses `pull_request` for PR events. It forwards
issue, issue-comment, same-repository PR, and PR-review events to the pinned
upstream dispatcher. The `fullsend-fork-pr.yaml` stub forwards fork PR open,
push, and ready-for-review events through `workflow_run`. The stub runs on a
GitHub-hosted runner with no permissions, checks out no code, and uploads no
artifacts. The default-branch dispatcher checks that the recorded head is
still current and that the PR author has triage permission or higher. The
stub may require maintainer approval under GitHub's fork workflow settings.
Dependabot PRs on the direct `pull_request` path are skipped. An authorized
`/fs-review` comment can request review when automatic review does not run.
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

## Current status

| Capability | Status |
| --- | --- |
| GitHub Actions OIDC authentication through ITPC WIF | Working |
| Vertex inference in `global` with Opus 5.5, Sonnet 4.6, Haiku 4.5, and Sonnet 5.5 | Working |
| Earlier v0.57.0 Claude triage, code, review, and GitHub token minting | Verified in November 23 agent runs |
| v0.59.0 workflows and fleet agents, including pi review and prioritize | Require validation after deployment |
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

On upgrade, compare the shim and thin caller with the matching Fullsend
scaffold. Retain the `migtools/crane` job guards, `VERTEX_*`
variable mappings, and selected secret forwarding. Update workflow commit
pins and all six fleet harness commit/integrity pins together. Inspect upstream
model aliases, persona frontmatter, and the fleet Vertex environment for changes
to the required model access, then run lint and actionlint.
The inherited fleet harnesses already pin their sandbox images by digest.

Crane uses the upstream `workflow_run` bridge for fork reviews. Its fork stub
omits the `closed` event because retro is request-only. Both v0.59.0 reusable
workflows accept the inputs used by Crane. The fleet harnesses supply the
updated sandbox image digests. On GitHub, new triage, review, prioritize, and risk assessment
results are posted as new comments and older results are minimized.

Check configuration changes from the repository root with Fullsend v0.59.0
and actionlint:

```bash
fullsend lint --forge github
actionlint .github/workflows/fullsend.yaml .github/workflows/fullsend-fork-pr.yaml .github/workflows/prioritize.yml .github/workflows/vertex-wif-smoke-test.yml
git diff --check
```

Lint resolves the six pinned harnesses and their dependencies. It may report
deprecations from upstream harnesses; inspect their origins before changing
repository configuration.

Release notes: [Fullsend v0.59.0](https://github.com/fullsend-ai/fullsend/releases/tag/v0.59.0)
and [fleet agents v0.59.0](https://github.com/fullsend-ai/agents/releases/tag/v0.59.0).

For deployment plans, test results, and pilot findings, see the
[Fullsend deployment and testing notes](https://github.com/aufi/move-crane/tree/main/fullsend-ai).
