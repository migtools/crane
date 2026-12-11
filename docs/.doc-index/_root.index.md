# _ROOT Documentation Index

## Overview
This documentation provides a comprehensive guide for using Crane, a Kubernetes migration tool designed for non-destructive workload movement between clusters. It covers the end-to-end migration pipeline—export, transform, apply, and validate—as well as advanced topics like stateful data migration, multi-stage Kustomize pipelines, and custom plugin development.

## Files Summary
*   **README.md**: Serves as the primary entry point, providing an overview of the Crane migration pipeline and links to installation, commands, concepts, and development guides.
*   **installation.md**: Details prerequisites, binary installation methods (release vs. source), verification steps, and a quick-start test.
*   **migration-tutorial.md**: Provides a step-by-step walkthrough for migrating stateless and stateful (PVC) applications between Kubernetes clusters, including post-migration verification and cleanup.
*   **multistage-pipeline.md**: Explains the architecture of Crane’s multi-stage Kustomize transform pipeline, including directory structure, stage priority, plugin execution, and dirty-check mechanisms.
*   **plugins.md**: Documents how Crane uses plugins for resource transformation, including the built-in Kubernetes plugin, community plugins like OpenShift, and requirements for developing custom plugins.
*   **pre-apply-validation-guide.md**: A technical guide for verifying manifests before deployment, covering dry-runs, RBAC audits, and dependency checks to prevent cluster inconsistencies.
*   **resource-compatibility.md**: Outlines the support boundaries between namespace-scoped and cluster-scoped resources, including permission requirements and specific warnings regarding namespace renaming and CRDs.
*   **storageclass-conversion.md**: Offers specific workflows for migrating persistent data to new StorageClasses, including renaming strategies and handling stateful data without downtime.

## Code Changes That Would Require Documentation Updates
*   **CLI Changes**: Modification of flags, removal/addition of subcommands (e.g., `export`, `transform`, `apply`, `validate`, `transfer-pvc`), or changes to default behaviors.
*   **Pipeline Architecture**: Changes to the `transform/` directory structure, naming conventions, or the `kustomization.yaml` generation logic.
*   **Plugin Interface**: Updates to the plugin executable specification, the way plugins read from `stdin`/`stdout`, or the default list of built-in plugins (e.g., `KubernetesPlugin`).
*   **Stateful Migration Logic**: Changes to the rsync/stunnel implementation, support for new cloud storage providers, or modification of how PVC names/namespaces are mapped.
*   **Default Configuration**: Changes to how Crane handles stage ordering (default numeric prefixes), priority assignment, or the discovery path for plugins (`~/.local/share/crane/plugins/`).
*   **Internal Validation**: Any changes to the `crane validate` logic, specifically how it assesses API compatibility or how it writes to `validate/report.json`.

## Key Technical Concepts
*   **Multi-Stage Pipeline**: Sequential execution of transformations using Kustomize.
*   **Non-Destructive Migration**: Pipeline approach (export → transform → apply) that keeps source workloads running.
*   **JSONPatch**: The mechanism used by plugins to clean and adapt resources.
*   **Stage Priority**: Numeric prefixing (e.g., `10_`, `20_`) used to control the execution order of transform stages.
*   **Dirty Check**: Mechanism protecting user-modified transform stages from being overwritten.
*   **Client/Server Dry-Run**: Methods for pre-validation of manifests using `kubectl apply --dry-run`.
*   **PVC Rename Map**: A flag-driven transformation for updating claim names in workload specs during migration.
*   **Stunnel/Rsync**: The underlying transport mechanism for `transfer-pvc`.
*   **Cluster/Namespace Scope**: The distinction in RBAC requirements and migration support.

## Related Components
*   **crane-lib**: The shared library providing the core logic for the built-in Kubernetes plugin.
*   **Kustomize**: The embedded engine used for rendering manifests and applying patches.
*   **Plugin Manager**: The subsystem responsible for installing, listing, and filtering plugins.
*   **Validation Engine**: The subsystem responsible for `crane validate` and generating JSON reports.
*   **Transfer Controller**: The subsystem responsible for temporary rsync pods, secrets, and ingresses during PVC movement.