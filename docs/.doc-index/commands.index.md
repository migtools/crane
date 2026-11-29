# COMMANDS Documentation Index

## Overview
This documentation area defines the command-line interface (CLI) for the `crane` tool, a migration utility designed for exporting, transforming, and deploying Kubernetes resources between clusters. It covers the end-to-end lifecycle, including data validation and specialized handling for PersistentVolumeClaims (PVCs).

## Files Summary
* **commands/apply.md**: Describes the process of applying kustomize patches to exported resources to produce deployment-ready YAML.
* **commands/export.md**: Explains how to discover and extract API resources from a source Kubernetes cluster into a local file structure.
* **commands/transfer-pvc.md**: Details the mechanisms for migrating PersistentVolumeClaim data using either direct network connectivity or indirect cloud storage.
* **commands/transform.md**: Documents the multi-stage transformation pipeline used to manipulate resources using Kustomize and plugins.
* **commands/validate.md**: Outlines the process for checking rendered manifests against a target cluster’s API surface to ensure compatibility.

## Code Changes That Would Require Documentation Updates
* **Flag Additions/Modifications**: Adding, renaming, or changing the default behavior of any CLI flag (e.g., adding a new `--storage-class-mapping` flag to `transfer-pvc`).
* **Output Structure Changes**: Any alteration to the generated file directory layouts (e.g., changing the structure of `output/resources/` or `transform/` directories).
* **New Plugin Support**: Adding new types of transformation plugins or changing the `Plugin` naming convention that triggers automatic stage creation.
* **Pipeline Logic Changes**: Modifications to the sequential nature of transform stages or how `crane apply` interacts with embedded Kustomize.
* **New Transfer Modes**: Updates to the `transfer-pvc` rsync or rclone integration, or changes to how `rclone.conf` or ephemeral secrets are handled.
* **API Validation Logic**: Changes to how GVK matching is performed or how offline API surface files are parsed/generated.
* **Audit Logging**: Changes to the location, format (JSON Lines), or content of the audit logs.
* **Default Behaviors**: Changing hard-coded defaults (e.g., changing the default audit path from `audit/.crane-audit.log`).

## Key Technical Concepts
* **GVK (GroupVersionKind)**: Used for API surface validation.
* **Kustomize/Krusty API**: The embedded engine used for resource patching and materialization.
* **Sequential Consistency**: The requirement that transformation stages be applied in order, where each stage processes the output of the previous one.
* **Indirect Transfer (via rclone)**: Migration workflow using intermediary cloud storage for clusters without direct connectivity.
* **Whiteout Resources**: Resources marked for deletion during the transformation process.
* **Split Workflow**: A specialized `transfer-pvc` mode for source/target clusters not reachable by a single CLI invocation.
* **API Resource Surface**: The set of available types/versions on a cluster, used for validation.
* **Impersonation**: Use of `--as` and `--as-extras` flags for RBAC-restricted migrations.

## Related Components
* **Kustomize (Krusty)**: The underlying engine for resource manipulation.
* **Rclone**: The backend used for PVC data transfer via cloud storage.
* **Kubernetes API Server**: The source and target for resource discovery and deployment.
* **Audit Logging Module**: The subsystem responsible for persistent, structured JSONL logging.
* **Plugin System**: The extensible framework for running custom transformation stages.
* **PVC Mover Pods**: The temporary rsync/rclone Pods injected into clusters during transfer.