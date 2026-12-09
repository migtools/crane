# crane apply

Apply transformations to exported resources and produce final manifests.

## Synopsis

```bash
crane apply [stage...] [flags]
```

## Description

`crane apply` runs embedded kustomize on each transform stage to apply patches, producing clean, declarative YAML ready for deployment to a target cluster. By default, all stages are applied sequentially to maintain consistency across the pipeline. The output includes both a single multi-document YAML file and individual resource files organized by namespace.

Kustomize is embedded directly in the Crane binary (via the krusty API), so no external `kubectl` dependency is needed.

### Progress and Reporting

`crane apply` writes a banner, three-phase progress display, and a summary to stderr so the terminal always shows what is happening:

```text
crane apply
transform-dir: /path/transform
output-dir:    /path/output
mode:          final selected stage → 30_LastPlugin

[1/3] kubectl kustomize (stage 30_LastPlugin) ...
[1/3] kubectl kustomize (stage 30_LastPlugin) ... ok
[2/3] Writing bundle ...
[2/3] Writing bundle ... /path/output/output.yaml
[3/3] Splitting multi-doc YAML into resource files ...
[3/3] Splitting multi-doc YAML into resource files ... 42 resources

Summary
-------
output:            /path/output/output.yaml
resources dir:     /path/output/resources/
resources written: 42
duration:          3s
Done.
```

| Field | Description |
|-------|-------------|
| `transform-dir` | Absolute path to the transform directory |
| `output-dir` | Absolute path to the output directory |
| `mode` | The final selected stage that kustomize built |
| `output` | Path to the consolidated multi-document YAML bundle |
| `resources dir` | Directory containing individual per-resource YAML files |
| `resources written` | Count of resource files successfully written to disk |
| `duration` | Elapsed time for the build, bundle-writing, and resource-splitting phases |

Per-resource detail (each file written or skipped) is available at `--debug` verbosity.

## Flags

| Flag | Short | Default | Description |
|------|-------|---------|-------------|
| `--transform-dir` | `-t` | `transform` | The path where transform stage directories are located |
| `--output-dir` | `-o` | `output` | The path where final manifests are written |
| `--kustomize-args` | | | Additional arguments for kustomize (e.g., `--enable-helm --helm-command=helm3`) |
| `--skip-cluster-scoped` | | `false` | Exclude cluster-scoped resources (ClusterRole, ClusterRoleBinding, CRD, etc.) from output. Useful for non-admin migration scenarios |
| `--overwrite` | | `false` | Overwrite the output directory if it already exists |
| `--ordered` | | `false` | Prefix resource filenames with a numeric order (e.g., `300_Role_`, `310_RoleBinding_`) so that `kubectl apply -f` processes dependencies before dependents. Useful when first apply fails due to missing referenced resources |
| `--audit-log` | | `audit/.crane-audit.log` | Path to the audit log file |

Stages are specified as positional arguments (e.g., `crane apply 10_KubernetesPlugin`). Stages can be specified by directory name or plugin name. If no stages are specified, all discovered stages are applied sequentially.

## Output Structure

```text
output/
├── output.yaml                      # All resources in a single multi-document YAML
└── resources/                       # Individual resource files
    ├── <namespace>/
    │   ├── Deployment_apps_v1_<ns>_<name>.yaml
    │   ├── Service__v1_<ns>_<name>.yaml
    │   └── ConfigMap__v1_<ns>_<name>.yaml
    └── _cluster/                    # Cluster-scoped resources (when not skipped)
        ├── ClusterRoleBinding_rbac.authorization.k8s.io_v1_clusterscoped_<name>.yaml
        └── ClusterRole_rbac.authorization.k8s.io_v1_clusterscoped_<name>.yaml
```

- **`output.yaml`** — Ready for `kubectl apply -f`
- **`resources/<namespace>/`** — Individual files for selective review or application
- **`resources/_cluster/`** — Cluster-scoped resources (omitted when `--skip-cluster-scoped` is set)

### Ordered Output (`--ordered`)

When `--ordered` is set, individual resource files in `output/resources/` are prefixed with a 3-digit order number based on resource kind. This ensures that `kubectl apply -f output/resources/<namespace>/` processes resources in dependency order (e.g., Role before RoleBinding, ConfigMap before Deployment).

```text
output/
└── resources/
    └── <namespace>/
        ├── 240_ConfigMap__v1_<ns>_<name>.yaml
        ├── 300_Role_rbac.authorization.k8s.io_v1_<ns>_<name>.yaml
        ├── 310_RoleBinding_rbac.authorization.k8s.io_v1_<ns>_<name>.yaml
        └── 340_Deployment_apps_v1_<ns>_<name>.yaml
```

Without `--ordered` (default), filenames have no prefix and `kubectl apply -f` processes them alphabetically, which can fail when a RoleBinding is applied before its referenced Role exists.

## Examples

### Apply all stages (default)

```bash
crane apply
```

### Apply with custom audit log path

```bash
crane apply --audit-log=/var/log/crane-audit.log
```

### Apply with custom directories

```bash
crane apply --transform-dir ./migration/transform --output-dir ./migration/output
```

### Apply a specific stage only

```bash
crane apply 10_KubernetesPlugin
```

### Skip cluster-scoped resources (non-admin migration)

When migrating without cluster-admin privileges, use `--skip-cluster-scoped` to exclude ClusterRoles, ClusterRoleBindings, CRDs, and other cluster-scoped resources from the output. These resources typically require admin permissions to create on the target cluster.

```bash
crane apply --skip-cluster-scoped
```

For a complete non-admin migration pipeline:

```bash
crane export -n my-app                    # Skips inaccessible resources gracefully
crane transform
crane apply --skip-cluster-scoped         # Excludes cluster-scoped resources
crane validate --context target-cluster   # Or use --api-resources for offline
```

### Pass additional kustomize arguments

```bash
crane apply --kustomize-args "--enable-helm --helm-command=helm3"
```

### Apply with dependency-ordered filenames

```bash
crane apply --ordered
kubectl apply -f output/resources/default/
```

### Deploy to target cluster

```bash
crane apply
kubectl apply -f output/output.yaml
```

## Common Errors

| Error | Cause | Solution |
|-------|-------|----------|
| `kustomization.yaml validation failed` | Invalid Kustomize syntax or missing resource files | Run `crane apply <stage>` to isolate the failing stage |
| `output directory "X" already exists` | Output directory from a previous run | Use `--overwrite` to replace it |
| `invalid stage name` | Stage name doesn't follow `<number>_<name>` format | Use a valid stage name like `10_KubernetesPlugin` |
| `invalid kustomize-args` | Unsupported or malformed kustomize arguments | Check supported kustomize flags |

## Next Steps

After applying, validate the manifests against your target cluster:

```bash
crane validate --input-dir output --context target-cluster
```

See [crane validate](./validate.md) for details. Or deploy directly:

```bash
kubectl apply -f output/output.yaml
```
