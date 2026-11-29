# DEVELOPMENT Documentation Index

## Overview
This documentation area provides a comprehensive guide for developers contributing to the Crane project. It covers project architecture, development environment setup, the plugin development lifecycle, testing strategies, and the integration of the Fullsend AI agent for GitHub-based workflow automation.

## Files Summary
*   **development/README.md**: Serves as the primary entry point, providing project structure, navigation, and a quick-reference guide for building, testing, and linting.
*   **development/architecture.md**: Details the pipeline-based design, including the export, transform, apply, and validate phases, along with data flow and PVC transfer mechanisms.
*   **development/fullsend.md**: Explains how to interact with the Fullsend code agent through GitHub comments to triage issues, request reviews, implement code, and manage prioritizations.
*   **development/fullsend_setup.md**: Outlines the administrative configuration, OIDC/WIF authentication, model routing, and security policies required for maintainers to operate the Fullsend AI fleet.
*   **development/plugin-development.md**: Defines the plugin system interface, detailing how external binaries interact with Kubernetes resources via stdin/stdout and JSONPatch operations.
*   **development/setup.md**: Lists prerequisites and procedures for setting up the local development environment, including building the binary, IDE configuration, and test cluster management.
*   **development/testing.md**: Describes unit and E2E testing standards, including table-driven test patterns, CI integration, and the use of golden manifests.
*   **development/vertex-wif-smoke-test.md**: Documents the diagnostic workflow used to verify Workload Identity Federation (WIF) and model availability on Google Vertex AI.

## Code Changes That Would Require Documentation Updates
*   **Pipeline Stages**: Adding, removing, or changing the logic in the export, transform, or apply phases.
*   **CLI Commands**: Creating new cobra commands, changing existing flag definitions, or modifying the `Options` struct handling.
*   **Plugin API/Interface**: Modifying the `PluginResponse` structure, the expected stdin/stdout JSON schema, or the binary discovery location.
*   **Fullsend Configuration**: Updating agent workflows, changing model IDs, modifying the `config.yaml`, or updating GitHub App/WIF authentication requirements.
*   **Testing Infrastructure**: Changing the `e2e-tests/` framework, updating how golden manifests are generated/validated, or altering CI workflow files.
*   **Internal Packages**: Refactoring core logic in `internal/transform`, `internal/validate`, or `internal/apply` that changes how the pipeline executes.

## Key Technical Concepts
*   **Kustomize Pipeline**: Using `krusty` API for resource transformation and application.
*   **JSONPatch (RFC 6902)**: The format used by plugins to communicate resource changes.
*   **Workload Identity Federation (WIF)**: The method used for authenticating with Google Cloud/Vertex AI.
*   **Dynamic Client**: Using `dynamic.Interface` to handle Kubernetes resource types without compile-time knowledge.
*   **Pipeline Stages**: Defined by `<priority>_<Name>` patterns for sequential execution.
*   **Fullsend Agents**: `triage`, `code`, `fix`, `review`, `retro`, and `prioritize` agent personas.
*   **Vertex AI Inference**: Routing to Opus, Sonnet, Haiku, or Gemini models.
*   **Golden Manifests**: Fixture-based output verification for E2E testing.

## Related Components
*   **Crane CLI (`cmd/`)**: CLI command implementations.
*   **Crane Internal Logic (`internal/`)**: Business logic for apply, transform, validate, and plugin orchestration.
*   **Plugin System**: External binaries located in `~/.local/share/crane/plugins/`.
*   **Fullsend Fleet**: The GitHub-integrated agent infrastructure.
*   **Konveyor Crane-lib**: The shared library for transformation logic.
*   **Kubernetes Discovery API**: Used by the validate phase and export phase for cluster introspection.