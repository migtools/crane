# Multi-Stage Kustomize Transform Pipeline

This document describes the multi-stage Kustomize transform pipeline feature for Crane, which replaces the previous JSONPatch file-per-resource workflow with a more flexible, scalable approach.

## Overview

The multi-stage pipeline allows transformations to be organized into sequential stages, where each stage can apply a different set of plugins to resources. Stages are processed in order based on their priority, and the output of one stage becomes the input for the next.

## Key Concepts

### Stage Directory Structure

Each stage is a directory following the naming convention `<priority>_<plugin-name>`:

```text
transform/
├── 10_KubernetesPlugin/
│   ├── input/
│   │   ├── deployment.yaml          # Grouped by resource type
│   │   ├── service.yaml
│   │   └── configmap.yaml
│   ├── new/                          # Plugin-generated new resources
│   ├── patches/
│   │   ├── deployment-myapp-default.yaml
│   │   └── service-myapp-default.yaml
│   ├── output/                       # Materialized output (next stage input)
│   ├── kustomization.yaml            # Generated Kustomize file
│   └── .crane-metadata.json          # Stage metadata with content hashes
├── 20_OpenshiftPlugin/
│   └── ...
└── 30_ImagestreamPlugin/
    └── ...
```

### Resource Grouping

Resources are grouped by type (kind + API group) into multi-document YAML files:
- Core resources: `deployment.yaml`, `service.yaml`, `pod.yaml`
- Non-core resources: `route.route.openshift.io.yaml`, `imagestream.image.openshift.io.yaml`
- New resources: Generated resources are written to the `new/` directory as minimal skeletons and reconstructed using patches.

### Kustomization File

Each stage contains a `kustomization.yaml` that references:
- **resources**: List of resource files from the `input/` and `new/` directories
- **patches**: Strategic merge patches or JSON patches with target selectors

Example:
```yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
- input/deployment.yaml
- new/Build.yaml
patches:
- path: patches/Build-my-app-build.yaml
  target:
    group: shipwright.io
    version: v1beta1
    kind: Build
    name: my-app-build
```

### Resource Cleanup via Plugins

Exported resources contain live/runtime metadata from the source cluster that must be removed before applying to a target cluster. Crane uses **plugins** to generate JSONPatch operations that clean these resources.

**Built-in Kubernetes Plugin**:

The `kubernetes` plugin (from `crane-lib`) automatically removes:
- `metadata.uid` - Cluster-assigned unique identifier
- `metadata.resourceVersion` - Etcd versioning field
- `metadata.creationTimestamp` - Original creation time
- `metadata.managedFields` - Server-side apply tracking
- `status` section - Runtime state

**How it works**:

1. **Transform phase**: Plugins analyze exported resources and generate JSONPatch operations. Plugins may also generate entirely new resources.
2. **Patches and resources written**: JSONPatch operations are saved in the `patches/` directory. Generated resource skeletons are saved in the `new/` directory.
3. **Apply phase**: Embedded kustomize applies patches to resources.
4. **Result**: Clean, declarative manifests ready for target cluster.

## CLI Usage

### Transform Command

#### Default Mode (All Plugins)

Create transform stages for all available plugins:

```bash
crane transform \
  --export-dir export \
  --transform-dir transform
```

This creates default stages for all available plugins and runs them to clean exported resources. Plugins are sorted alphabetically and assigned priorities starting at 10, incrementing by 5.

**Plugin Filtering** (optional):

To skip specific plugins:

```bash
crane transform \
  --export-dir export \
  --transform-dir transform \
  --skip-plugins OpenshiftPlugin
```

#### Multi-Stage Mode

Execute specific stages using positional arguments:

```bash
# Run a specific stage
crane transform 20_OpenshiftPlugin

# Run multiple specific stages
crane transform 10_KubernetesPlugin 20_OpenshiftPlugin
```

#### Force Overwrite

Override dirty check protection:

```bash
crane transform --force 10_KubernetesPlugin
```

### Apply Command

#### Apply All Stages (Default)

Apply all stages sequentially:

```bash
crane apply \
  --transform-dir transform \
  --output-dir output
```

This applies all stages using embedded kustomize and writes the result to `output/output.yaml`.

#### Apply Specific Stages

Apply specific stages using positional arguments:

```bash
crane apply 10_KubernetesPlugin
crane apply 10_KubernetesPlugin 20_OpenshiftPlugin
```

If no stages are specified, all discovered stages are applied sequentially to ensure sequential consistency.

## Priority Assignment

### Auto-Assignment

Plugin priorities are automatically assigned from stage directory names:

```go
// Stage directories
10_KubernetesPlugin    → plugin "kubernetes" gets priority 10
20_OpenshiftPlugin     → plugin "openshift" gets priority 20
30_ImagestreamPlugin   → plugin "imagestream" gets priority 30
```

### Recommended Priority Order

The system provides heuristic-based recommendations:

| Plugin Type        | Recommended Priority | Keywords                    |
|-------------------|--------------------|------------------------------|
| Kubernetes Core   | 10                 | kubernetes, k8s, core        |
| OpenShift         | 20                 | openshift, ocp               |
| Namespace/Project | 30                 | namespace, project           |
| Security          | 40                 | security, scc, psp           |
| Network           | 50                 | network, route, ingress      |
| Storage           | 60                 | storage, pvc, pv             |
| Image             | 70                 | image, imagestream, registry |
| Build             | 80                 | build, buildconfig           |
| Custom            | 90                 | custom, app, application     |

## Stage Chaining

Stages are chained automatically based on priority order:

```text
export/ → 10_KubernetesPlugin/ → 20_OpenshiftPlugin/ → 30_ImagestreamPlugin/ → output/
```

Each stage:
1. Reads input resources (from export or previous stage)
2. Applies transformations via plugins
3. Writes output to its stage directory
4. Next stage uses this output as input

## Workflow Examples

### Example 1: Simple Transform and Apply

```bash
# Export resources from source cluster
crane export --kubeconfig source.yaml --export-dir export

# Transform resources (single stage)
crane transform --export-dir export --transform-dir transform

# Apply transformations
crane apply --transform-dir transform --output-dir output

# Deploy to target cluster
kubectl apply -f output/output.yaml
```

### Example 2: Multi-Stage Pipeline

```bash
# Export resources
crane export --kubeconfig source.yaml --export-dir export

# Create Kubernetes base transformations
crane transform \
  --export-dir export \
  --transform-dir transform \
  10_KubernetesPlugin

# Create OpenShift-specific transformations
crane transform \
  --transform-dir transform \
  20_OpenshiftPlugin

# Create ImageStream transformations
crane transform \
  --transform-dir transform \
  30_ImagestreamPlugin

# Apply all stages
crane apply --transform-dir transform --output-dir output
```

### Example 3: Iterative Development

```bash
# Initial transform
crane transform --export-dir export --transform-dir transform

# Make manual edits to resources in transform/10_KubernetesPlugin/input/
# Edit deployment.yaml to add annotations, etc.

# Try to re-run transform (will fail due to dirty check)
crane transform --export-dir export --transform-dir transform
# Error: contains user modifications

# Force overwrite if needed
crane transform --export-dir export --transform-dir transform --force

# Or preserve changes by creating a new stage
crane transform 20_custom
```

## Migration from JSONPatch Workflow

### Old Workflow

```text
transform/
├── namespace/
│   └── default/
│       └── deployment/
│           └── myapp.json          # JSONPatch per resource
```

### New Workflow

```text
transform/
└── 10_KubernetesPlugin/
    ├── input/
    │   └── deployment.yaml         # Grouped by type
    ├── patches/
    │   └── deployment-myapp-default.yaml
    ├── output/                     # Materialized output
    └── kustomization.yaml
```

### Benefits

1. **Reduced File Count**: Resources grouped by type instead of one file per resource
2. **Standard Format**: Uses Kustomize, a widely adopted tool
3. **Stage Chaining**: Supports multi-stage pipelines for complex transformations
4. **Better Diff**: Deterministic ordering produces stable Git diffs
5. **Dirty Check**: Prevents accidental overwrites of user modifications

## Advanced Features

### Stage Validation

Validate stage names before applying:

```go
import (
    "github.com/konveyor/crane/internal/transform"
)

// Validate stage names
stages, err := transform.DiscoverStages(transformDir)
if err != nil {
    fmt.Printf("failed to discover stages: %v\n", err)
}

for _, stage := range stages {
    if err := transform.ValidateStageName(stage.DirName); err != nil {
        fmt.Printf("Invalid stage name %s: %v\n", stage.DirName, err)
    }
}
```

### Custom Stage Naming

Generate stage names with priority numbers:

```go
import "github.com/konveyor/crane/internal/transform"

// Generate a stage name with priority
stageName := transform.GenerateStageName(15, "my-plugin")
// Returns: "15_my-plugin"

// Validate a stage name
err := transform.ValidateStageName("15_my-plugin")
if err != nil {
    // Handle invalid stage name
}
```

## Troubleshooting

### Issue: Transform fails with "contains user modifications"

**Cause**: Stage directory has been manually edited after creation.

**Solution**:
1. Use `--force` to overwrite changes
2. Create a new stage to preserve changes (e.g., `crane transform 20_custom`)
3. Commit changes to Git before re-running transform

### Issue: Apply fails with "kustomization.yaml validation failed"

**Cause**: Invalid Kustomize syntax or missing resources.

**Solution**:
1. Check kustomization.yaml syntax
2. Verify all resource files exist in input/
3. Run `crane apply <stage>` to isolate the failing stage

### Issue: Resources not appearing in output

**Cause**: Resources may be whiteout (excluded) by plugins.

**Solution**:
1. Check `whiteout-report.yaml` in stage directory
2. Review plugin configuration
3. Check plugin logs for whiteout decisions

### Issue: Patches not being applied

**Cause**: Patch file or target selector may be incorrect.

**Solution**:
1. Verify patch file exists in patches/
2. Check target selector matches resource metadata
3. Review `ignored-patches-report.yaml` for conflicts

## Best Practices

1. **Stage Naming**: Use descriptive names that indicate the transformation purpose
   - Good: `10_KubernetesPlugin-base`, `20_OpenshiftPlugin-routes`, `30_security-context`
   - Bad: `10_stage1`, `20_stage2`

2. **Priority Spacing**: Leave gaps (10, 20, 30) to allow insertion of new stages

3. **Version Control**: Commit transform directories to Git to track changes

4. **Testing**: Always test transformed output before applying to production

5. **Incremental Changes**: Use separate stages for different concerns (security, networking, storage)

6. **Documentation**: Include README.md in transform directory explaining pipeline purpose

## API Reference

### Transform Package

```go
// Stage discovery
stages, err := transform.DiscoverStages(transformDir)

// Stage filtering
selector := transform.StageSelector{
    FromStage: "20_OpenshiftPlugin",
    ToStage:   "30_ImagestreamPlugin",
}
filtered := transform.FilterStages(stages, selector)

// Stage navigation
first := transform.GetFirstStage(stages)
last := transform.GetLastStage(stages)
prev := transform.GetPreviousStage(stages, currentStage)
next := transform.GetNextStage(stages, currentStage)

// Stage name validation and generation
err = transform.ValidateStageName("10_KubernetesPlugin")
stageName := transform.GenerateStageName(10, "kubernetes")
```

### Apply Package

```go
// Kustomize apply (embedded — no kubectl dependency)
applier := &apply.KustomizeApplier{
    Log:               logger,
    TransformDir:      transformDir,
    OutputDir:         outputDir,
    SkipClusterScoped: false,
}

// Apply a single stage
err = applier.ApplySingleStage("10_KubernetesPlugin")

// Apply multiple stages with selector
selector := transform.StageSelector{
    FromStage: "10_KubernetesPlugin",
    ToStage:   "30_ImagestreamPlugin",
}
_, err = applier.ApplyMultiStage(selector)

// Apply all stages sequentially
_, err = applier.ApplyMultiStage(transform.StageSelector{})
```

## Further Reading

- [Kustomize Documentation](https://kubectl.docs.kubernetes.io/references/kustomize/)
- [Crane Plugin Development](./development/plugin-development.md)
- [Transform Architecture](./development/architecture.md)

## Manual/Non-Plugin Stages

Stages don't have to correspond to a plugin. If a stage directory name doesn't match any available plugin, the resources pass through unchanged.

**Use case**: Manual transformation stages where you want to hand-edit resources.

> **Warning — Namespace renaming:** If you manually rename the namespace in resource files within a custom stage (for example, changing `namespace: old-ns` to `namespace: new-ns`), Crane does not automatically update **ClusterRoleBinding subjects** referencing the old namespace name, or **NetworkPolicy `namespaceSelector`** entries matching the old namespace by label (e.g., `kubernetes.io/metadata.name: old-ns`). These will silently break after migration. Manually update them as well.

### Example

```bash
# Create a multi-stage pipeline
crane transform 10_KubernetesPlugin   # Plugin-backed
crane transform 50_ManualEdits        # No matching plugin
crane transform 90_FinalCleanup       # No matching plugin
```

**What happens:**

1. **10_KubernetesPlugin**: Resources transformed by KubernetesPlugin (removes metadata.uid, etc.)
2. **50_ManualEdits**: Resources copied unchanged to `transform/50_ManualEdits/input/`
   - No plugins match "ManualEdits" 
   - No patches generated
   - You can manually edit resources in this stage
3. **90_FinalCleanup**: Resources from previous stage copied unchanged
   - User can add manual patches or edits

### Behavior

When stage name doesn't match any plugin:
- `filterPluginsByStage()` returns empty list `[]`
- `runner.Run()` called with empty plugin list
- Resources written unchanged (no transformations)
- No patches generated
- **This is intentional** - allows user-controlled stages

### Mixed Pipeline Example

```text
export/
└── resources/
    └── deployment.yaml (raw export with uid, resourceVersion, etc.)
        ↓
transform/10_KubernetesPlugin/  (plugin: removes server-managed fields)
└── input/deployment.yaml (cleaned)
        ↓
transform/50_ManualEdits/       (no plugin: user edits)
└── input/deployment.yaml (manually edited)
        ↓
transform/90_CustomPlugin/      (plugin: custom transformations)
└── input/deployment.yaml (custom patches applied)
        ↓
output/output.yaml (final result)
```
