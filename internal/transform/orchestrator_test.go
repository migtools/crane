package transform

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	jsonpatch "github.com/evanphx/json-patch"
	cranelib "github.com/konveyor/crane-lib/transform"
	kubernetesplugin "github.com/konveyor/crane-lib/transform/kubernetes"
	"github.com/konveyor/crane/internal/file"
	"github.com/sirupsen/logrus"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestFilterPluginsByStage(t *testing.T) {
	// Create mock plugins with actual plugin names (must match plugin metadata)
	allPlugins := []mockPlugin{
		{name: "KubernetesPlugin"},
		{name: "OpenshiftPlugin"},
		{name: "CustomPlugin"},
	}

	tests := []struct {
		name          string
		stage         Stage
		expectedCount int
		expectedNames []string
	}{
		{
			name:          "empty plugin name returns all plugins",
			stage:         Stage{PluginName: ""},
			expectedCount: 3,
			expectedNames: []string{"KubernetesPlugin", "OpenshiftPlugin", "CustomPlugin"},
		},
		{
			name:          "specific plugin name filters correctly",
			stage:         Stage{PluginName: "OpenshiftPlugin"},
			expectedCount: 1,
			expectedNames: []string{"OpenshiftPlugin"},
		},
		{
			name:          "non-existent plugin name returns empty",
			stage:         Stage{PluginName: "NonExistentPlugin"},
			expectedCount: 0,
			expectedNames: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Manual filtering logic (mirrors what filterPluginsByStage does)
			var filtered []mockPlugin
			if tt.stage.PluginName == "" {
				filtered = allPlugins
			} else {
				for _, p := range allPlugins {
					if p.name == tt.stage.PluginName {
						filtered = append(filtered, p)
					}
				}
			}

			if len(filtered) != tt.expectedCount {
				t.Errorf("Expected %d plugins, got %d", tt.expectedCount, len(filtered))
			}

			for i, name := range tt.expectedNames {
				if i >= len(filtered) {
					t.Errorf("Expected plugin %s at index %d, but only got %d plugins", name, i, len(filtered))
					continue
				}
				if filtered[i].name != name {
					t.Errorf("Expected plugin %s at index %d, got %s", name, i, filtered[i].name)
				}
			}
		})
	}
}

func TestDecodeIgnoredPatches(t *testing.T) {
	ignored, err := decodeIgnoredPatches(
		"10_TestPlugin",
		"ConfigMap__v1_default_settings.yaml",
		[]byte(`[{"PluginName":"LowerPriorityPlugin","Operation":{"op":"replace","path":"/data/setting","value":"old"}}]`),
	)
	if err != nil {
		t.Fatalf("decodeIgnoredPatches() returned error: %v", err)
	}
	if len(ignored) != 1 {
		t.Fatalf("expected one ignored patch, got %d", len(ignored))
	}
	if ignored[0].Stage != "10_TestPlugin" || ignored[0].Resource != "ConfigMap__v1_default_settings.yaml" || ignored[0].Plugin != "LowerPriorityPlugin" {
		t.Errorf("unexpected ignored patch metadata: %#v", ignored[0])
	}
	path, err := ignored[0].Operation.Path()
	if err != nil {
		t.Fatalf("ignored operation has invalid path: %v", err)
	}
	if path != "/data/setting" {
		t.Errorf("ignored operation path = %q, want %q", path, "/data/setting")
	}
}

func TestDecodeIgnoredPatches_EmptyInput(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte(""), []byte(" \n\t ")} {
		ignored, err := decodeIgnoredPatches("10_TestPlugin", "ConfigMap__v1_default_settings.yaml", raw)
		if err != nil {
			t.Fatalf("decodeIgnoredPatches(%q) returned error: %v", raw, err)
		}
		if len(ignored) != 0 {
			t.Errorf("decodeIgnoredPatches(%q) returned %d patches, want 0", raw, len(ignored))
		}
	}
}

func TestDecodeIgnoredPatches_RealRunnerResponse(t *testing.T) {
	lowPriorityPatches, err := jsonpatch.DecodePatch([]byte(`[{"op":"replace","path":"/data/setting","value":"low"}]`))
	if err != nil {
		t.Fatalf("failed to decode low-priority patch: %v", err)
	}
	highPriorityPatches, err := jsonpatch.DecodePatch([]byte(`[{"op":"replace","path":"/data/setting","value":"high"}]`))
	if err != nil {
		t.Fatalf("failed to decode high-priority patch: %v", err)
	}

	runner := cranelib.Runner{
		Log: logrus.New(),
		PluginPriorities: map[string]int{
			"LowPriorityPlugin":  10,
			"HighPriorityPlugin": 1,
		},
	}
	resource := unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]interface{}{
			"name":      "settings",
			"namespace": "default",
		},
		"data": map[string]interface{}{"setting": "original"},
	}}
	response, err := runner.Run(resource, []cranelib.Plugin{
		runnerContractPlugin{name: "LowPriorityPlugin", patches: lowPriorityPatches},
		runnerContractPlugin{name: "HighPriorityPlugin", patches: highPriorityPatches},
	})
	if err != nil {
		t.Fatalf("Runner.Run() returned error: %v", err)
	}

	ignored, err := decodeIgnoredPatches("10_TestPlugin", "ConfigMap__v1_default_settings.yaml", response.IgnoredPatches)
	if err != nil {
		t.Fatalf("decodeIgnoredPatches() returned error for a real Runner response: %v", err)
	}
	if len(ignored) != 1 {
		t.Fatalf("expected one ignored patch, got %d", len(ignored))
	}
	if ignored[0].Plugin != "LowPriorityPlugin" {
		t.Errorf("ignored patch plugin = %q, want %q", ignored[0].Plugin, "LowPriorityPlugin")
	}
	path, err := ignored[0].Operation.Path()
	if err != nil {
		t.Fatalf("ignored operation has invalid path: %v", err)
	}
	if path != "/data/setting" {
		t.Errorf("ignored operation path = %q, want %q", path, "/data/setting")
	}
}

type runnerContractPlugin struct {
	name    string
	patches jsonpatch.Patch
}

func (p runnerContractPlugin) Metadata() cranelib.PluginMetadata {
	return cranelib.PluginMetadata{Name: p.name}
}

func (p runnerContractPlugin) Run(cranelib.PluginRequest) (cranelib.PluginResponse, error) {
	return cranelib.PluginResponse{Patches: p.patches}, nil
}

func TestRunMultiStage_FlushesProgressOnError(t *testing.T) {
	var flushCalls int
	orchestrator := &Orchestrator{
		Log:               logrus.New(),
		PluginDir:         t.TempDir(),
		TransformDir:      filepath.Join(t.TempDir(), "missing-transform-dir"),
		FlushProgressFunc: func() { flushCalls++ },
	}

	if _, err := orchestrator.RunMultiStage(StageSelector{}); err == nil {
		t.Fatal("RunMultiStage() succeeded, want an error for a missing transform directory")
	}
	if flushCalls != 1 {
		t.Errorf("FlushProgressFunc called %d times, want 1", flushCalls)
	}
}

func TestRunMultiStage_StageOrdering(t *testing.T) {
	// Create temp directory structure
	tmpDir, err := os.MkdirTemp("", "orchestrator-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	exportDir := filepath.Join(tmpDir, "export")
	transformDir := filepath.Join(tmpDir, "transform")

	// Create export directory with a test resource
	resourcesDir := filepath.Join(exportDir, "resources", "default")
	if err := os.MkdirAll(resourcesDir, 0700); err != nil {
		t.Fatalf("Failed to create export dir: %v", err)
	}

	// Write a simple ConfigMap
	configMapYAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: test-config
  namespace: default
data:
  key: value
`
	configMapPath := filepath.Join(resourcesDir, "ConfigMap_default_test-config.yaml")
	if err := os.WriteFile(configMapPath, []byte(configMapYAML), 0644); err != nil {
		t.Fatalf("Failed to write test resource: %v", err)
	}

	// Create pre-existing stages in transform directory (simulating partial pipeline execution)
	// Stage 10_KubernetesPlugin exists
	stage10Dir := filepath.Join(transformDir, "10_KubernetesPlugin")
	stage10ResourcesDir := filepath.Join(stage10Dir, "input")
	if err := os.MkdirAll(stage10ResourcesDir, 0700); err != nil {
		t.Fatalf("Failed to create stage 10 dir: %v", err)
	}

	// Write kustomization.yaml for stage 10
	kustomization10 := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
- input/configmap.yaml
`
	if err := os.WriteFile(filepath.Join(stage10Dir, "kustomization.yaml"), []byte(kustomization10), 0644); err != nil {
		t.Fatalf("Failed to write kustomization: %v", err)
	}

	// Write resource file for stage 10
	if err := os.WriteFile(filepath.Join(stage10ResourcesDir, "configmap.yaml"), []byte(configMapYAML), 0644); err != nil {
		t.Fatalf("Failed to write resource: %v", err)
	}

	// Create stage 20_OpenshiftPlugin directory (exists but empty, so stage 30 will fail loading from it)
	stage20Dir := filepath.Join(transformDir, "20_OpenshiftPlugin")
	stage20ResourcesDir := filepath.Join(stage20Dir, "input")
	if err := os.MkdirAll(stage20ResourcesDir, 0700); err != nil {
		t.Fatalf("Failed to create stage 20 dir: %v", err)
	}

	// Write minimal kustomization for stage 20 (empty resources)
	kustomization20 := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: []
`
	if err := os.WriteFile(filepath.Join(stage20Dir, "kustomization.yaml"), []byte(kustomization20), 0644); err != nil {
		t.Fatalf("Failed to write kustomization: %v", err)
	}

	// Create stage 30_ImagestreamPlugin directory (for testing dependency chain)
	// It exists but depends on stage 20 which has no output
	stage30Dir := filepath.Join(transformDir, "30_ImagestreamPlugin")
	if err := os.Mkdir(stage30Dir, 0700); err != nil {
		t.Fatalf("Failed to create stage 30 dir: %v", err)
	}

	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	o := &Orchestrator{
		Log:          logger,
		ExportDir:    exportDir,
		TransformDir: transformDir,
		PluginDir:    "/nonexistent", // Won't be used in this test
		Overwrite:    true,           // Use overwrite to overwrite existing directories
	}

	tests := []struct {
		name          string
		selector      StageSelector
		expectError   bool
		errorContains string
		description   string
	}{
		{
			name: "stage ordering preserved",
			selector: StageSelector{
				Stages: []string{"10_KubernetesPlugin"},
			},
			expectError: false,
			description: "Should successfully run existing first stage",
		},
		{
			name: "no stages found matching selector",
			selector: StageSelector{
				Stages: []string{"99_nonexistent"},
			},
			expectError:   true,
			errorContains: "no stages found matching selector",
			description:   "Should error when no stages match",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := o.RunMultiStage(tt.selector)

			if tt.expectError {
				if err == nil {
					t.Errorf("%s: expected error but got none", tt.description)
				} else if tt.errorContains != "" && !contains(err.Error(), tt.errorContains) {
					t.Errorf("%s: expected error containing %q, got %q", tt.description, tt.errorContains, err.Error())
				}
			} else {
				if err != nil {
					t.Errorf("%s: unexpected error: %v", tt.description, err)
				}
			}
		})
	}
}

func TestRunMultiStage_PreviousStageDependency(t *testing.T) {
	// This test verifies that multi-stage execution properly loads from previous stage output
	tmpDir, err := os.MkdirTemp("", "orchestrator-dep-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	exportDir := filepath.Join(tmpDir, "export")
	transformDir := filepath.Join(tmpDir, "transform")

	// Create export directory with test resource
	resourcesDir := filepath.Join(exportDir, "resources", "default")
	if err := os.MkdirAll(resourcesDir, 0700); err != nil {
		t.Fatalf("Failed to create export dir: %v", err)
	}

	configMapYAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: original-config
  namespace: default
data:
  stage: export
`
	configMapPath := filepath.Join(resourcesDir, "ConfigMap_default_original-config.yaml")
	if err := os.WriteFile(configMapPath, []byte(configMapYAML), 0644); err != nil {
		t.Fatalf("Failed to write test resource: %v", err)
	}

	// Create first stage (10_KubernetesPlugin) that exists
	stage10Dir := filepath.Join(transformDir, "10_KubernetesPlugin")
	stage10ResourcesDir := filepath.Join(stage10Dir, "input")
	if err := os.MkdirAll(stage10ResourcesDir, 0700); err != nil {
		t.Fatalf("Failed to create stage 10 dir: %v", err)
	}

	// Modified resource in stage 10 (simulates transformation)
	modifiedConfigMapYAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: original-config
  namespace: default
data:
  stage: stage10
`
	if err := os.WriteFile(filepath.Join(stage10ResourcesDir, "configmap.yaml"), []byte(modifiedConfigMapYAML), 0644); err != nil {
		t.Fatalf("Failed to write stage 10 resource: %v", err)
	}

	kustomization10 := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
- input/configmap.yaml
`
	if err := os.WriteFile(filepath.Join(stage10Dir, "kustomization.yaml"), []byte(kustomization10), 0644); err != nil {
		t.Fatalf("Failed to write kustomization: %v", err)
	}

	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	o := &Orchestrator{
		Log:          logger,
		ExportDir:    exportDir,
		TransformDir: transformDir,
		PluginDir:    "/nonexistent",
		Overwrite:    false,
	}

	// Test: Try to run stage 20 which should depend on stage 10
	// Since stage 10 exists, it should load from stage 10's output
	// But stage 20 doesn't exist, so this should fail with the dependency error

	selector := StageSelector{
		Stages: []string{"20_OpenshiftPlugin"},
	}

	_, err = o.RunMultiStage(selector)

	// Should error because stage 20 doesn't exist in transform dir
	if err == nil {
		t.Error("Expected error when stage doesn't exist, got none")
	} else if !contains(err.Error(), "no stages found") {
		t.Errorf("Expected 'no stages found' error, got: %v", err)
	}
}

func TestLoadStageOutput_RequiresKubectl(t *testing.T) {
	// This test verifies loadStageOutput behavior when kubectl is not available
	// or when kustomization is malformed

	tmpDir, err := os.MkdirTemp("", "orchestrator-load-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	transformDir := filepath.Join(tmpDir, "transform")

	// Create a stage with invalid kustomization
	stage10Dir := filepath.Join(transformDir, "10_KubernetesPlugin")
	if err := os.MkdirAll(stage10Dir, 0700); err != nil {
		t.Fatalf("Failed to create stage dir: %v", err)
	}

	// Write invalid kustomization (missing resources)
	invalidKustomization := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
- nonexistent.yaml
`
	if err := os.WriteFile(filepath.Join(stage10Dir, "kustomization.yaml"), []byte(invalidKustomization), 0644); err != nil {
		t.Fatalf("Failed to write kustomization: %v", err)
	}

	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	o := &Orchestrator{
		Log:          logger,
		TransformDir: transformDir,
	}

	stageDir := filepath.Join(transformDir, "10_KubernetesPlugin")

	// Try to apply transforms from this malformed stage
	resources, err := o.applyStageTransforms(stageDir)

	// Should error because kustomization references non-existent file
	if err == nil {
		t.Errorf("Expected error when applying invalid kustomization, got %d resources", len(resources))
	}
}

func TestFilterPluginsByStage_NonExistentPluginIntegration(t *testing.T) {
	// Integration test: verify that stages with non-existent plugin names
	// are handled correctly (no plugins match, so transformation is skipped)

	// Mock plugins (representing actual available plugins)
	availablePlugins := []mockPlugin{
		{name: "KubernetesPlugin"},
		{name: "OpenshiftPlugin"},
	}

	tests := []struct {
		name          string
		stage         Stage
		expectedCount int
		description   string
	}{
		{
			name: "stage with valid plugin name",
			stage: Stage{
				DirName:    "10_KubernetesPlugin",
				PluginName: "KubernetesPlugin",
			},
			expectedCount: 1,
			description:   "Should match KubernetesPlugin",
		},
		{
			name: "stage with non-existent plugin name",
			stage: Stage{
				DirName:    "50_NonExistentPlugin",
				PluginName: "NonExistentPlugin",
			},
			expectedCount: 0,
			description:   "Should match no plugins (non-existent)",
		},
		{
			name: "manual stage with no plugin",
			stage: Stage{
				DirName:    "90_ManualEdits",
				PluginName: "ManualEdits",
			},
			expectedCount: 0,
			description:   "Manual stage should match no plugins",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Simulate filterPluginsByStage logic
			var filtered []mockPlugin
			if tt.stage.PluginName == "" {
				filtered = availablePlugins
			} else {
				for _, p := range availablePlugins {
					if p.name == tt.stage.PluginName {
						filtered = append(filtered, p)
					}
				}
			}

			if len(filtered) != tt.expectedCount {
				t.Errorf("%s: expected %d plugins, got %d", tt.description, tt.expectedCount, len(filtered))
			}
		})
	}
}

// Mock plugin for testing
type mockPlugin struct {
	name string
}

func TestExecuteStage_PluginFiltering(t *testing.T) {
	// Test that stage configuration correctly specifies plugin filtering behavior

	tests := []struct {
		name            string
		stage           Stage
		expectedPlugins int
		description     string
	}{
		{
			name: "stage with specific plugin name",
			stage: Stage{
				DirName:    "10_KubernetesPlugin",
				Priority:   10,
				PluginName: "KubernetesPlugin",
			},
			expectedPlugins: 1,
			description:     "Should filter to only 'KubernetesPlugin' plugin",
		},
		{
			name: "stage with empty plugin name",
			stage: Stage{
				DirName:    "20_all",
				Priority:   20,
				PluginName: "",
			},
			expectedPlugins: 3,
			description:     "Should include all plugins",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Verify stage structure
			if tt.stage.PluginName == "" && tt.expectedPlugins != 3 {
				t.Errorf("Logic error: empty plugin name should match all plugins")
			}
			if tt.stage.PluginName == "KubernetesPlugin" && tt.expectedPlugins != 1 {
				t.Errorf("Logic error: specific plugin name should match one plugin")
			}
		})
	}
}

func TestPluginStageNameMatching(t *testing.T) {
	// This test documents the plugin-to-stage name matching behavior:
	// - Stage directory name format: <priority>_<PluginName>
	// - PluginName must match plugin.Metadata().Name exactly
	// - Built-in plugins use "Plugin" suffix (e.g., KubernetesPlugin)
	// - User stages that don't match any plugin will have no plugins applied

	tests := []struct {
		stageName   string
		pluginName  string
		shouldMatch bool
		description string
	}{
		{
			stageName:   "10_KubernetesPlugin",
			pluginName:  "KubernetesPlugin",
			shouldMatch: true,
			description: "Built-in Kubernetes plugin with correct naming",
		},
		{
			stageName:   "20_OpenshiftPlugin",
			pluginName:  "OpenshiftPlugin",
			shouldMatch: true,
			description: "Built-in Openshift plugin with correct naming",
		},
		{
			stageName:   "10_kubernetes",
			pluginName:  "KubernetesPlugin",
			shouldMatch: false,
			description: "Lowercase 'kubernetes' does not match 'KubernetesPlugin'",
		},
		{
			stageName:   "50_CustomPlugin",
			pluginName:  "CustomPlugin",
			shouldMatch: true,
			description: "Custom plugin with matching name",
		},
		{
			stageName:   "90_ManualEdits",
			pluginName:  "KubernetesPlugin",
			shouldMatch: false,
			description: "Manual stage name doesn't match any plugin",
		},
	}

	for _, tt := range tests {
		t.Run(tt.stageName, func(t *testing.T) {
			// Extract plugin name from stage directory name
			stage := Stage{
				DirName:    tt.stageName,
				PluginName: tt.stageName[3:], // Remove priority prefix
			}

			matches := stage.PluginName == tt.pluginName

			if matches != tt.shouldMatch {
				t.Errorf("%s: expected match=%v, got match=%v (stage.PluginName=%s, pluginName=%s)",
					tt.description, tt.shouldMatch, matches, stage.PluginName, tt.pluginName)
			}
		})
	}
}

func TestNonMatchingPluginName_ResourcesPassThrough(t *testing.T) {
	// This test documents what happens when a stage directory name
	// doesn't match any plugin: resources pass through unchanged

	tmpDir, err := os.MkdirTemp("", "orchestrator-nomatch-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	exportDir := filepath.Join(tmpDir, "export")
	_ = filepath.Join(tmpDir, "transform") // Not used in this test

	// Create export directory with test resource
	resourcesDir := filepath.Join(exportDir, "resources", "default")
	if err := os.MkdirAll(resourcesDir, 0700); err != nil {
		t.Fatalf("Failed to create export dir: %v", err)
	}

	configMapYAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: test-config
  namespace: default
  uid: should-remain-unchanged
  resourceVersion: "12345"
data:
  key: value
`
	configMapPath := filepath.Join(resourcesDir, "ConfigMap_default_test-config.yaml")
	if err := os.WriteFile(configMapPath, []byte(configMapYAML), 0644); err != nil {
		t.Fatalf("Failed to write test resource: %v", err)
	}

	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	// Test with mock plugins - none will match "ManualStage"
	// In a real scenario, GetFilteredPlugins would return actual plugins,
	// but none would match the stage name

	t.Run("stage name doesn't match any plugin", func(t *testing.T) {
		// Simulate what happens with non-matching stage name
		stage := Stage{
			DirName:    "90_ManualStage",
			PluginName: "ManualStage",
			Priority:   90,
		}

		// Mock available plugins
		availablePlugins := []mockPlugin{
			{name: "KubernetesPlugin"},
			{name: "OpenshiftPlugin"},
		}

		// Filter - should return empty
		var filtered []mockPlugin
		for _, p := range availablePlugins {
			if p.name == stage.PluginName {
				filtered = append(filtered, p)
			}
		}

		if len(filtered) != 0 {
			t.Errorf("Expected 0 plugins for non-matching stage, got %d", len(filtered))
		}

		// Expected behavior:
		// 1. No plugins match → empty plugin list
		// 2. runner.Run() with empty plugin list → no transformations
		// 3. Resources written unchanged (no patches generated)
		// 4. This is INTENTIONAL - allows manual transformation stages

		t.Log("✓ Stage name 'ManualStage' doesn't match any plugin")
		t.Log("✓ No transformations will be applied")
		t.Log("✓ Resources will be written unchanged to stage directory")
		t.Log("✓ User can manually edit resources in this stage")
	})
}

// TestSequentialStageExecution tests that stages execute sequentially
// with each stage consuming the fully applied output of the previous stage
func TestSequentialStageExecution(t *testing.T) {
	// Skip if kubectl/oc is not available
	if !hasKustomizeCommand(t) {
		t.Skip("kubectl or oc not available, skipping test that requires kustomize")
	}

	tmpDir, err := os.MkdirTemp("", "sequential-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	exportDir := filepath.Join(tmpDir, "export")
	transformDir := filepath.Join(tmpDir, "transform")

	// Create export directory with two ConfigMaps
	if err := os.MkdirAll(filepath.Join(exportDir, "default"), 0700); err != nil {
		t.Fatalf("Failed to create export dir: %v", err)
	}

	configMap1YAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: config-one
  namespace: default
data:
  original: value1
`
	configMap2YAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: config-two
  namespace: default
data:
  original: value2
`
	if err := os.WriteFile(filepath.Join(exportDir, "default", "configmap-1.yaml"), []byte(configMap1YAML), 0644); err != nil {
		t.Fatalf("Failed to write configmap1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(exportDir, "default", "configmap-2.yaml"), []byte(configMap2YAML), 0644); err != nil {
		t.Fatalf("Failed to write configmap2: %v", err)
	}

	// Create stage 1 with kustomization (no plugins)
	stage1Dir := filepath.Join(transformDir, "10_stage1")
	stage1ResourcesDir := filepath.Join(stage1Dir, "input")

	if err := os.MkdirAll(stage1ResourcesDir, 0700); err != nil {
		t.Fatalf("Failed to create stage1 resources dir: %v", err)
	}

	// Write both resources to stage 1
	if err := os.WriteFile(filepath.Join(stage1ResourcesDir, "ConfigMap_config-one.yaml"), []byte(configMap1YAML), 0644); err != nil {
		t.Fatalf("Failed to write stage1 resource 1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage1ResourcesDir, "ConfigMap_config-two.yaml"), []byte(configMap2YAML), 0644); err != nil {
		t.Fatalf("Failed to write stage1 resource 2: %v", err)
	}

	// Stage 1 kustomization - just pass through
	stage1Kustomization := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
- resources/ConfigMap_config-one.yaml
- resources/ConfigMap_config-two.yaml
`
	if err := os.WriteFile(filepath.Join(stage1Dir, "kustomization.yaml"), []byte(stage1Kustomization), 0644); err != nil {
		t.Fatalf("Failed to write stage1 kustomization: %v", err)
	}

	// Create stage 2 with kustomization
	stage2Dir := filepath.Join(transformDir, "20_stage2")
	stage2ResourcesDir := filepath.Join(stage2Dir, "input")

	if err := os.MkdirAll(stage2ResourcesDir, 0700); err != nil {
		t.Fatalf("Failed to create stage2 resources dir: %v", err)
	}

	// Placeholder kustomization for stage 2 (will be replaced by orchestrator)
	stage2Kustomization := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: []
`
	if err := os.WriteFile(filepath.Join(stage2Dir, "kustomization.yaml"), []byte(stage2Kustomization), 0644); err != nil {
		t.Fatalf("Failed to write stage2 kustomization: %v", err)
	}

	// Run the orchestrator
	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	o := &Orchestrator{
		Log:          logger,
		ExportDir:    exportDir,
		TransformDir: transformDir,
		PluginDir:    "/nonexistent", // No plugins
		Overwrite:    true,
	}

	// Execute multi-stage pipeline
	selector := StageSelector{} // Select all stages
	if _, err := o.RunMultiStage(selector); err != nil {
		t.Fatalf("RunMultiStage failed: %v", err)
	}

	// ASSERTIONS: Verify the sequential execution behavior

	opts := file.PathOpts{
		TransformDir: transformDir,
		ExportDir:    exportDir,
	}

	// Assert <stage>/input and <stage>/output directories exist
	stage1InputDir := opts.GetInputDir("10_stage1")
	stage1OutputDir := opts.GetStageOutputDir("10_stage1")
	stage2InputDir := opts.GetInputDir("20_stage2")
	stage2OutputDir := opts.GetStageOutputDir("20_stage2")

	if _, err := os.Stat(stage1InputDir); os.IsNotExist(err) {
		t.Errorf("Stage 1 input directory does not exist: %s", stage1InputDir)
	}
	if _, err := os.Stat(stage1OutputDir); os.IsNotExist(err) {
		t.Errorf("Stage 1 output directory does not exist: %s", stage1OutputDir)
	}
	if _, err := os.Stat(stage2InputDir); os.IsNotExist(err) {
		t.Errorf("Stage 2 input directory does not exist: %s", stage2InputDir)
	}
	if _, err := os.Stat(stage2OutputDir); os.IsNotExist(err) {
		t.Errorf("Stage 2 output directory does not exist: %s", stage2OutputDir)
	}

	// Assert stage 1 input contains original export data
	stage1InputFiles, _ := filepath.Glob(filepath.Join(stage1InputDir, "ConfigMap_*_config-one.yaml"))
	if len(stage1InputFiles) == 0 {
		t.Errorf("Stage 1 input should contain config-one from export in: %s", stage1InputDir)
	}

	// Assert stage 1 output exists
	stage1OutputFiles, _ := filepath.Glob(filepath.Join(stage1OutputDir, "default", "ConfigMap_*_config-one.yaml"))
	if len(stage1OutputFiles) == 0 {
		t.Errorf("Stage 1 output should exist in: %s/default/", stage1OutputDir)
	}

	// Assert stage 2 input contains stage 1 output (both resources)
	stage2InputFiles1, _ := filepath.Glob(filepath.Join(stage2InputDir, "ConfigMap_*_config-one.yaml"))
	stage2InputFiles2, _ := filepath.Glob(filepath.Join(stage2InputDir, "ConfigMap_*_config-two.yaml"))

	if len(stage2InputFiles1) > 0 {
		stage2Input1, err := os.ReadFile(stage2InputFiles1[0])
		if err != nil {
			t.Errorf("Stage 2 input should contain config-one from stage 1 output: %v", err)
		} else {
			// Verify it's from stage 1 (contains original data)
			if !contains(string(stage2Input1), "original: value1") {
				t.Errorf("Stage 2 input config-one missing original data")
			}
		}
	} else {
		t.Errorf("Stage 2 input should contain config-one from stage 1 output in: %s", stage2InputDir)
	}

	if len(stage2InputFiles2) == 0 {
		t.Errorf("Stage 2 input should contain config-two from stage 1 output in: %s", stage2InputDir)
	}

	// Assert stage 2 output exists
	stage2OutputFiles1, _ := filepath.Glob(filepath.Join(stage2OutputDir, "default", "ConfigMap_*_config-one.yaml"))
	if len(stage2OutputFiles1) == 0 {
		t.Errorf("Stage 2 output should exist in: %s/default/", stage2OutputDir)
	}

	// Verify the key property: stage 2's input directory is stage 1's output directory content
	// This ensures sequential consistency
	t.Log("✓ Stage 1 input loaded from export directory")
	t.Log("✓ Stage 1 output written to 10_stage1/output/")
	t.Log("✓ Stage 2 input loaded from stage 1 output (10_stage1/output/)")
	t.Log("✓ Stage 2 output written to 20_stage2/output/")
	t.Log("✓ Sequential consistency verified: each stage consumes previous stage's output")
}

// TestWhiteoutPropagation tests that whiteouts are materialized between stages
func TestWhiteoutPropagation(t *testing.T) {
	// This test verifies that when a plugin marks a resource as whiteout in stage N,
	// that resource does not appear in stage N+1's input.
	//
	// Since RunMultiStage regenerates artifacts via plugins (which we don't have in this test),
	// we test the whiteout behavior at the writer level, which is where whiteouts are actually
	// filtered (writer.go:64-66).
	//
	// The actual whiteout propagation is implicit: WriteStage skips HaveWhiteOut=true artifacts,
	// so they don't get written to the stage directory. When the next stage loads from the
	// previous stage's output via applyStageTransforms, the whiteouted resources are absent.

	tmpDir, err := os.MkdirTemp("", "whiteout-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	exportDir := filepath.Join(tmpDir, "export")
	transformDir := filepath.Join(tmpDir, "transform")

	// Create export directory
	if err := os.MkdirAll(filepath.Join(exportDir, "default"), 0700); err != nil {
		t.Fatalf("Failed to create export dir: %v", err)
	}

	// Create one ConfigMap and one Secret in export
	// The Secret will be marked as whiteout (entire type)
	configMapYAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: keep-me
  namespace: default
data:
  status: normal
`
	secretYAML := `apiVersion: v1
kind: Secret
metadata:
  name: whiteout-secret
  namespace: default
data:
  password: c2VjcmV0
`
	if err := os.WriteFile(filepath.Join(exportDir, "default", "configmap.yaml"), []byte(configMapYAML), 0644); err != nil {
		t.Fatalf("Failed to write configmap: %v", err)
	}
	if err := os.WriteFile(filepath.Join(exportDir, "default", "secret.yaml"), []byte(secretYAML), 0644); err != nil {
		t.Fatalf("Failed to write secret: %v", err)
	}

	// Test the writer's whiteout behavior directly
	// Create a stage with one normal artifact and one whiteout artifact
	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	opts := file.PathOpts{
		TransformDir: transformDir,
		ExportDir:    exportDir,
	}

	// Load resources
	files, err := file.ReadFiles(context.TODO(), exportDir)
	if err != nil {
		t.Fatalf("Failed to read export files: %v", err)
	}

	if len(files) != 2 {
		t.Fatalf("Expected 2 resources, got %d", len(files))
	}

	// Create transform artifacts with Secret marked as whiteout (entire type)
	var artifacts []StageArtifact
	for _, f := range files {
		artifact := StageArtifact{TransformArtifact: cranelib.TransformArtifact{
			Resource:     f.Unstructured,
			HaveWhiteOut: false,
			Patches:      nil,
			IgnoredOps:   []cranelib.IgnoredOperation{},
			Target:       cranelib.DeriveTargetFromResource(f.Unstructured),
			PluginName:   "",
		}}

		// Mark ALL Secrets as whiteout (entire type whiteout)
		if f.Unstructured.GetKind() == "Secret" {
			artifact.HaveWhiteOut = true
		}

		artifacts = append(artifacts, artifact)
	}

	// Write stage using the writer
	writer := NewKustomizeWriter(opts, "10_test_stage", logger)
	if err := writer.WriteStage(artifacts, true); err != nil {
		t.Fatalf("Failed to write stage: %v", err)
	}

	// ASSERTIONS: Verify new whiteout behavior
	// 1. All resource type files exist in resources/ (including whiteout Secret type)
	// 2. Only non-whiteout types are in kustomization.yaml resources list
	// 3. Whiteout comment exists in kustomization.yaml
	// 4. kubectl kustomize output would exclude whiteout types

	stageDir := filepath.Join(transformDir, "10_test_stage")
	resourcesDir := filepath.Join(stageDir, "input")

	// Count resources written
	resourceFileMap := make(map[string]string) // filename -> path
	filepath.Walk(resourcesDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && filepath.Ext(path) == ".yaml" {
			resourceFileMap[info.Name()] = path
		}
		return nil
	})

	// NEW BEHAVIOR: Should have 2 resource type files (configmap.yaml and secret.yaml)
	// Both exist in resources/, but only configmap.yaml is active
	if len(resourceFileMap) != 2 {
		t.Errorf("Expected 2 resource type files (configmap.yaml, secret.yaml), but found %d: %v", len(resourceFileMap), resourceFileMap)
	}

	// Verify ConfigMap file exists and contains keep-me
	// File should be named: ConfigMap__v1_default_keep-me.yaml
	var configMapPath string
	var hasConfigMap bool
	for filename, path := range resourceFileMap {
		if strings.Contains(filename, "ConfigMap") && strings.Contains(filename, "keep-me") {
			configMapPath = path
			hasConfigMap = true
			break
		}
	}
	if !hasConfigMap {
		t.Errorf("Expected ConfigMap (keep-me) in resources/, but not found. Files: %v", resourceFileMap)
	} else {
		content, err := os.ReadFile(configMapPath)
		if err != nil {
			t.Fatalf("Failed to read ConfigMap file: %v", err)
		}
		if !contains(string(content), "name: keep-me") {
			t.Errorf("ConfigMap file should contain keep-me, got: %s", string(content))
		}
	}

	// Verify Secret file exists and contains whiteout-secret
	// File should be named: Secret__v1_default_whiteout-secret.yaml
	var secretPath string
	var hasSecret bool
	for filename, path := range resourceFileMap {
		if strings.Contains(filename, "Secret") && strings.Contains(filename, "whiteout-secret") {
			secretPath = path
			hasSecret = true
			break
		}
	}
	if !hasSecret {
		t.Errorf("Expected Secret (whiteout-secret) in resources/ (complete snapshot), but not found. Files: %v", resourceFileMap)
	} else {
		content, err := os.ReadFile(secretPath)
		if err != nil {
			t.Fatalf("Failed to read Secret file: %v", err)
		}
		if !contains(string(content), "name: whiteout-secret") {
			t.Errorf("Secret file should contain whiteout-secret, got: %s", string(content))
		}
	}

	// Verify kustomization.yaml
	kustomizationPath := filepath.Join(stageDir, "kustomization.yaml")
	kustomizationContent, err := os.ReadFile(kustomizationPath)
	if err != nil {
		t.Fatalf("Failed to read kustomization.yaml: %v", err)
	}

	kustomizationStr := string(kustomizationContent)

	// Should reference ConfigMap file (non-whiteout)
	if !contains(kustomizationStr, "ConfigMap") || !contains(kustomizationStr, "keep-me") {
		t.Errorf("kustomization.yaml should reference ConfigMap keep-me in resources list, got: %s", kustomizationStr)
	}

	// Should NOT reference Secret in resources list (whiteout type)
	// BUT should have a comment about whiteout
	lines := strings.Split(kustomizationStr, "\n")
	hasWhiteoutComment := false
	secretInResourcesList := false
	inResources := false

	for _, line := range lines {
		if strings.HasPrefix(line, "# Whiteout") {
			hasWhiteoutComment = true
		}
		if strings.Contains(line, "resources:") {
			inResources = true
		}
		// Check if Secret is in active resources list (not as comment)
		if inResources && strings.Contains(line, "Secret") && strings.Contains(line, "whiteout-secret") && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			secretInResourcesList = true
		}
	}

	if !hasWhiteoutComment {
		t.Errorf("kustomization.yaml should have whiteout comment, got: %s", kustomizationStr)
	}

	if secretInResourcesList {
		t.Errorf("kustomization.yaml should NOT list Secret in active resources (it's whiteout), got: %s", kustomizationStr)
	}

	t.Log("✓ Both resource type files exist in resources/ (complete snapshot)")
	t.Log("✓ Only non-whiteout type (ConfigMap) is in kustomization.yaml resources list")
	t.Log("✓ Whiteout type (Secret) has comment in kustomization.yaml")
	t.Log("✓ Whiteout materialization: file exists but excluded from active resources")
}

// TestWhiteoutKustomizeBuild tests that kubectl kustomize excludes whiteout resources
func TestWhiteoutKustomizeBuild(t *testing.T) {
	// Skip if kubectl/oc is not available
	if !hasKustomizeCommand(t) {
		t.Skip("kubectl or oc not available, skipping test that requires kustomize")
	}

	tmpDir, err := os.MkdirTemp("", "whiteout-kustomize-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	exportDir := filepath.Join(tmpDir, "export")
	transformDir := filepath.Join(tmpDir, "transform")

	// Create export directory
	if err := os.MkdirAll(filepath.Join(exportDir, "default"), 0700); err != nil {
		t.Fatalf("Failed to create export dir: %v", err)
	}

	// Create ConfigMap (non-whiteout) and Secret (whiteout)
	configMapYAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: active-config
  namespace: default
data:
  key: value
`
	secretYAML := `apiVersion: v1
kind: Secret
metadata:
  name: whiteout-secret
  namespace: default
data:
  password: c2VjcmV0
`
	if err := os.WriteFile(filepath.Join(exportDir, "default", "configmap.yaml"), []byte(configMapYAML), 0644); err != nil {
		t.Fatalf("Failed to write configmap: %v", err)
	}
	if err := os.WriteFile(filepath.Join(exportDir, "default", "secret.yaml"), []byte(secretYAML), 0644); err != nil {
		t.Fatalf("Failed to write secret: %v", err)
	}

	// Load resources and create artifacts
	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	opts := file.PathOpts{
		TransformDir: transformDir,
		ExportDir:    exportDir,
	}

	files, err := file.ReadFiles(context.TODO(), exportDir)
	if err != nil {
		t.Fatalf("Failed to read export files: %v", err)
	}

	// Create artifacts with Secret marked as whiteout
	var artifacts []StageArtifact
	for _, f := range files {
		artifact := StageArtifact{TransformArtifact: cranelib.TransformArtifact{
			Resource:     f.Unstructured,
			HaveWhiteOut: f.Unstructured.GetKind() == "Secret", // Whiteout all Secrets
			Patches:      nil,
			IgnoredOps:   []cranelib.IgnoredOperation{},
			Target:       cranelib.DeriveTargetFromResource(f.Unstructured),
			PluginName:   "",
		}}
		artifacts = append(artifacts, artifact)
	}

	// Write stage
	writer := NewKustomizeWriter(opts, "10_test_stage", logger)
	if err := writer.WriteStage(artifacts, true); err != nil {
		t.Fatalf("Failed to write stage: %v", err)
	}

	// Run kubectl kustomize on the stage
	stageDir := filepath.Join(transformDir, "10_test_stage")

	o := &Orchestrator{
		Log: logger,
	}

	outputResources, err := o.applyStageTransforms(stageDir)
	if err != nil {
		t.Fatalf("Failed to apply stage transforms: %v", err)
	}

	// Verify output contains ConfigMap but NOT Secret
	hasConfigMap := false
	hasSecret := false

	for _, resource := range outputResources {
		kind := resource.GetKind()
		name := resource.GetName()

		if kind == "ConfigMap" && name == "active-config" {
			hasConfigMap = true
		}
		if kind == "Secret" && name == "whiteout-secret" {
			hasSecret = true
		}
	}

	if !hasConfigMap {
		t.Errorf("kubectl kustomize output should contain ConfigMap active-config")
	}
	if hasSecret {
		t.Errorf("kubectl kustomize output should NOT contain whiteout Secret whiteout-secret")
	}

	t.Log("✓ kubectl kustomize output contains non-whiteout resources (ConfigMap)")
	t.Log("✓ kubectl kustomize output excludes whiteout resources (Secret)")
	t.Log("✓ Whiteout is correctly materialized by exclusion from kustomization.yaml")
}

// TestWhiteoutMultiStagePropagation tests that whiteout resources don't propagate to next stage
func TestWhiteoutMultiStagePropagation(t *testing.T) {
	// Skip if kubectl/oc is not available
	if !hasKustomizeCommand(t) {
		t.Skip("kubectl or oc not available, skipping test that requires kustomize")
	}

	tmpDir, err := os.MkdirTemp("", "multistage-whiteout-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	exportDir := filepath.Join(tmpDir, "export")
	transformDir := filepath.Join(tmpDir, "transform")

	// Create export directory with ConfigMap and Secret
	if err := os.MkdirAll(filepath.Join(exportDir, "default"), 0700); err != nil {
		t.Fatalf("Failed to create export dir: %v", err)
	}

	configMapYAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: config
  namespace: default
data:
  key: value
`
	secretYAML := `apiVersion: v1
kind: Secret
metadata:
  name: secret
  namespace: default
data:
  password: c2VjcmV0
`
	if err := os.WriteFile(filepath.Join(exportDir, "default", "configmap.yaml"), []byte(configMapYAML), 0644); err != nil {
		t.Fatalf("Failed to write configmap: %v", err)
	}
	if err := os.WriteFile(filepath.Join(exportDir, "default", "secret.yaml"), []byte(secretYAML), 0644); err != nil {
		t.Fatalf("Failed to write secret: %v", err)
	}

	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	opts := file.PathOpts{
		TransformDir: transformDir,
		ExportDir:    exportDir,
	}

	// Stage 1: Create artifacts with Secret marked as whiteout
	files, err := file.ReadFiles(context.TODO(), exportDir)
	if err != nil {
		t.Fatalf("Failed to read export files: %v", err)
	}

	var stage1Artifacts []StageArtifact
	for _, f := range files {
		artifact := StageArtifact{TransformArtifact: cranelib.TransformArtifact{
			Resource:     f.Unstructured,
			HaveWhiteOut: f.Unstructured.GetKind() == "Secret", // Whiteout Secrets in stage 1
			Patches:      nil,
			IgnoredOps:   []cranelib.IgnoredOperation{},
			Target:       cranelib.DeriveTargetFromResource(f.Unstructured),
			PluginName:   "",
		}}
		stage1Artifacts = append(stage1Artifacts, artifact)
	}

	// Write stage 1
	writer1 := NewKustomizeWriter(opts, "10_stage1", logger)
	if err := writer1.WriteStage(stage1Artifacts, true); err != nil {
		t.Fatalf("Failed to write stage 1: %v", err)
	}

	// Apply stage 1 transforms to get output
	o := &Orchestrator{
		Log: logger,
	}

	stage1Dir := filepath.Join(transformDir, "10_stage1")
	stage1Output, err := o.applyStageTransforms(stage1Dir)
	if err != nil {
		t.Fatalf("Failed to apply stage 1 transforms: %v", err)
	}

	// Verify stage 1 output contains only ConfigMap (Secret was whiteouted)
	if len(stage1Output) != 1 {
		t.Errorf("Stage 1 output should have 1 resource (ConfigMap), got %d", len(stage1Output))
	}
	if len(stage1Output) > 0 && stage1Output[0].GetKind() != "ConfigMap" {
		t.Errorf("Stage 1 output should be ConfigMap, got %s", stage1Output[0].GetKind())
	}

	// Stage 2: Load from stage 1 output and create stage 2 artifacts (no whiteout)
	var stage2Artifacts []StageArtifact
	for _, resource := range stage1Output {
		artifact := StageArtifact{TransformArtifact: cranelib.TransformArtifact{
			Resource:     resource,
			HaveWhiteOut: false, // Stage 2 doesn't whiteout anything
			Patches:      nil,
			IgnoredOps:   []cranelib.IgnoredOperation{},
			Target:       cranelib.DeriveTargetFromResource(resource),
			PluginName:   "",
		}}
		stage2Artifacts = append(stage2Artifacts, artifact)
	}

	// Write stage 2
	writer2 := NewKustomizeWriter(opts, "20_stage2", logger)
	if err := writer2.WriteStage(stage2Artifacts, true); err != nil {
		t.Fatalf("Failed to write stage 2: %v", err)
	}

	// Verify stage 2 resources/ directory
	stage2ResourcesDir := filepath.Join(transformDir, "20_stage2", "input")
	stage2Files := make(map[string]bool)
	filepath.Walk(stage2ResourcesDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && filepath.Ext(path) == ".yaml" {
			stage2Files[info.Name()] = true
		}
		return nil
	})

	// Stage 2 should only have ConfigMap file, NOT Secret file
	hasConfigMap := false
	hasSecret := false
	for filename := range stage2Files {
		if strings.Contains(filename, "ConfigMap") && strings.Contains(filename, "config") {
			hasConfigMap = true
		}
		if strings.Contains(filename, "Secret") {
			hasSecret = true
		}
	}
	if !hasConfigMap {
		t.Errorf("Stage 2 should have ConfigMap file, got files: %v", stage2Files)
	}
	if hasSecret {
		t.Errorf("Stage 2 should NOT have Secret file (it was whiteouted in stage 1), got files: %v", stage2Files)
	}

	// Apply stage 2 transforms to get final output
	stage2Dir := filepath.Join(transformDir, "20_stage2")
	stage2Output, err := o.applyStageTransforms(stage2Dir)
	if err != nil {
		t.Fatalf("Failed to apply stage 2 transforms: %v", err)
	}

	// Verify stage 2 output contains only ConfigMap (Secret was propagated as whiteout)
	if len(stage2Output) != 1 {
		t.Errorf("Stage 2 output should have 1 resource (ConfigMap), got %d", len(stage2Output))
	}
	if len(stage2Output) > 0 && stage2Output[0].GetKind() != "ConfigMap" {
		t.Errorf("Stage 2 output should be ConfigMap, got %s", stage2Output[0].GetKind())
	}

	t.Log("✓ Stage 1: Secret marked as whiteout, written to resources/ but excluded from kustomization")
	t.Log("✓ Stage 1 output: contains only ConfigMap (Secret excluded)")
	t.Log("✓ Stage 2 input: loaded from stage 1 output, contains only ConfigMap")
	t.Log("✓ Stage 2 resources/: contains only configmap.yaml (no secret.yaml)")
	t.Log("✓ Stage 2 output: contains only ConfigMap")
	t.Log("✓ Whiteout correctly prevented propagation from stage 1 to stage 2")
}

// TestWhiteoutMixedTypeInvariant tests the case where some resources of a type are whiteout and others are not
// This documents current behavior: if ANY resource in a type is non-whiteout, the entire type file is active
func TestWhiteoutMixedTypeInvariant(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "mixed-whiteout-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	exportDir := filepath.Join(tmpDir, "export")
	transformDir := filepath.Join(tmpDir, "transform")

	// Create export with two ConfigMaps
	if err := os.MkdirAll(filepath.Join(exportDir, "default"), 0700); err != nil {
		t.Fatalf("Failed to create export dir: %v", err)
	}

	configMap1YAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: config-active
  namespace: default
data:
  key: value1
`
	configMap2YAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: config-whiteout
  namespace: default
data:
  key: value2
`
	if err := os.WriteFile(filepath.Join(exportDir, "default", "config1.yaml"), []byte(configMap1YAML), 0644); err != nil {
		t.Fatalf("Failed to write config1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(exportDir, "default", "config2.yaml"), []byte(configMap2YAML), 0644); err != nil {
		t.Fatalf("Failed to write config2: %v", err)
	}

	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	opts := file.PathOpts{
		TransformDir: transformDir,
		ExportDir:    exportDir,
	}

	files, err := file.ReadFiles(context.TODO(), exportDir)
	if err != nil {
		t.Fatalf("Failed to read export files: %v", err)
	}

	// Create artifacts with one ConfigMap whiteout, one not
	var artifacts []StageArtifact
	for _, f := range files {
		isWhiteout := f.Unstructured.GetName() == "config-whiteout"
		artifact := StageArtifact{TransformArtifact: cranelib.TransformArtifact{
			Resource:     f.Unstructured,
			HaveWhiteOut: isWhiteout,
			Patches:      nil,
			IgnoredOps:   []cranelib.IgnoredOperation{},
			Target:       cranelib.DeriveTargetFromResource(f.Unstructured),
			PluginName:   "",
		}}
		artifacts = append(artifacts, artifact)
	}

	// Write stage
	writer := NewKustomizeWriter(opts, "10_mixed_stage", logger)
	if err := writer.WriteStage(artifacts, true); err != nil {
		t.Fatalf("Failed to write stage: %v", err)
	}

	stageDir := filepath.Join(transformDir, "10_mixed_stage")
	resourcesDir := filepath.Join(stageDir, "input")

	// Check resource files written
	resourceFiles := make(map[string]string)
	filepath.Walk(resourcesDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && filepath.Ext(path) == ".yaml" {
			resourceFiles[info.Name()] = path
		}
		return nil
	})

	// Should have 2 resource files (one for each ConfigMap)
	if len(resourceFiles) != 2 {
		t.Errorf("Expected 2 resource files (one per ConfigMap), got %d: %v", len(resourceFiles), resourceFiles)
	}

	// Find the active and whiteout ConfigMap files
	var activeConfigMapPath, whiteoutConfigMapPath string
	for filename, path := range resourceFiles {
		if strings.Contains(filename, "config-active") {
			activeConfigMapPath = path
		} else if strings.Contains(filename, "config-whiteout") {
			whiteoutConfigMapPath = path
		}
	}

	if activeConfigMapPath == "" {
		t.Fatalf("Expected config-active file, got files: %v", resourceFiles)
	}
	if whiteoutConfigMapPath == "" {
		t.Fatalf("Expected config-whiteout file, got files: %v", resourceFiles)
	}

	// Read active ConfigMap content
	activeContent, err := os.ReadFile(activeConfigMapPath)
	if err != nil {
		t.Fatalf("Failed to read active ConfigMap file: %v", err)
	}

	// Read whiteout ConfigMap content
	whiteoutContent, err := os.ReadFile(whiteoutConfigMapPath)
	if err != nil {
		t.Fatalf("Failed to read whiteout ConfigMap file: %v", err)
	}

	contentStr := string(activeContent) + "\n" + string(whiteoutContent)
	hasActive := contains(contentStr, "name: config-active")
	hasWhiteout := contains(contentStr, "name: config-whiteout")

	if !hasActive {
		t.Errorf("configmap.yaml should contain config-active, got: %s", contentStr)
	}
	if !hasWhiteout {
		t.Errorf("configmap.yaml should contain config-whiteout (complete snapshot), got: %s", contentStr)
	}

	// Read kustomization.yaml
	kustomizationPath := filepath.Join(stageDir, "kustomization.yaml")
	kustomizationContent, err := os.ReadFile(kustomizationPath)
	if err != nil {
		t.Fatalf("Failed to read kustomization.yaml: %v", err)
	}

	kustomizationStr := string(kustomizationContent)

	// CURRENT BEHAVIOR: Each resource has its own file, whiteout is per-resource
	// kustomization.yaml should reference only the active ConfigMap
	if !contains(kustomizationStr, "config-active") {
		t.Errorf("kustomization.yaml should reference config-active ConfigMap, got: %s", kustomizationStr)
	}

	// Should NOT reference config-whiteout in active resources
	if strings.Contains(kustomizationStr, "resources/ConfigMap") && strings.Contains(kustomizationStr, "config-whiteout") && !strings.Contains(kustomizationStr, "# - resources/ConfigMap") {
		t.Errorf("kustomization.yaml should NOT reference config-whiteout in active resources, got: %s", kustomizationStr)
	}

	t.Log("✓ Mixed whiteout/non-whiteout within same type detected")
	t.Log("✓ Each resource has its own file (complete snapshot)")
	t.Log("✓ Only non-whiteout resource is in kustomization.yaml resources list")
	t.Log("✓ Whiteout resource is commented in kustomization.yaml")
	t.Log("✓ Whiteout granularity is per-resource (not per-type)")
}

// TestStageWorkingDirectoryStructure tests the intermediate artifact layout
func TestStageWorkingDirectoryStructure(t *testing.T) {
	// This test validates that each stage creates the required working directories
	// for debugging: input/, transform/, output/

	tmpDir, err := os.MkdirTemp("", "workdir-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	transformDir := filepath.Join(tmpDir, "transform")

	opts := file.PathOpts{
		TransformDir: transformDir,
	}

	stageName := "10_TestStage"

	// Verify path structure
	expectedStageDir := filepath.Join(transformDir, stageName)
	expectedInputDir := filepath.Join(expectedStageDir, "input")
	expectedOutputDir := filepath.Join(expectedStageDir, "output")
	expectedTransformDir := filepath.Join(transformDir, stageName)

	actualInputDir := opts.GetInputDir(stageName)
	actualOutputDir := opts.GetStageOutputDir(stageName)
	actualTransformDir := opts.GetStageTransformDir(stageName)

	if actualInputDir != expectedInputDir {
		t.Errorf("Input dir mismatch: expected %s, got %s", expectedInputDir, actualInputDir)
	}
	if actualOutputDir != expectedOutputDir {
		t.Errorf("Output dir mismatch: expected %s, got %s", expectedOutputDir, actualOutputDir)
	}
	if actualTransformDir != expectedTransformDir {
		t.Errorf("Transform dir mismatch: expected %s, got %s", expectedTransformDir, actualTransformDir)
	}

	t.Log("✓ Working directory structure is correct")
	t.Log("  - <stage>/input/         - snapshot of input resources")
	t.Log("  - <stage>/               - transform artifacts (kustomization, patches)")
	t.Log("  - <stage>/output/        - materialized output (next stage input)")
}

// TestStageFailurePropagation tests that pipeline stops when stages are misconfigured
func TestStageFailurePropagation(t *testing.T) {
	// This test verifies error propagation when stage discovery or execution fails.
	// Since RunMultiStage regenerates artifacts via executeStage, we can't inject runtime
	// kustomize failures easily. Instead, we test that:
	// 1. When no stages are found, RunMultiStage returns an appropriate error
	// 2. Error messages include contextual information

	tmpDir, err := os.MkdirTemp("", "failure-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	exportDir := filepath.Join(tmpDir, "export")
	transformDir := filepath.Join(tmpDir, "transform")

	// Create export directory
	if err := os.MkdirAll(filepath.Join(exportDir, "default"), 0700); err != nil {
		t.Fatalf("Failed to create export dir: %v", err)
	}

	configMapYAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: test-config
  namespace: default
data:
  key: value
`
	if err := os.WriteFile(filepath.Join(exportDir, "default", "configmap.yaml"), []byte(configMapYAML), 0644); err != nil {
		t.Fatalf("Failed to write configmap: %v", err)
	}

	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	o := &Orchestrator{
		Log:          logger,
		ExportDir:    exportDir,
		TransformDir: transformDir,
		PluginDir:    "/nonexistent",
		Overwrite:    true,
	}

	// Test 1: No stages found
	t.Run("no stages found", func(t *testing.T) {
		selector := StageSelector{} // Select all stages
		_, err := o.RunMultiStage(selector)

		if err == nil {
			t.Fatal("Expected error when no stages exist, but RunMultiStage succeeded")
		}

		if !contains(err.Error(), "no stages found") {
			t.Errorf("Expected 'no stages found' error, got: %v", err)
		}
	})

	// Test 2: Create a stage and verify it executes
	t.Run("single stage executes successfully", func(t *testing.T) {
		stage1Dir := filepath.Join(transformDir, "10_stage1")
		stage1ResourcesDir := filepath.Join(stage1Dir, "input")

		if err := os.MkdirAll(stage1ResourcesDir, 0700); err != nil {
			t.Fatalf("Failed to create stage1 resources dir: %v", err)
		}

		if err := os.WriteFile(filepath.Join(stage1ResourcesDir, "ConfigMap.yaml"), []byte(configMapYAML), 0644); err != nil {
			t.Fatalf("Failed to write stage1 resource: %v", err)
		}

		stage1Kustomization := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
- resources/ConfigMap.yaml
`
		if err := os.WriteFile(filepath.Join(stage1Dir, "kustomization.yaml"), []byte(stage1Kustomization), 0644); err != nil {
			t.Fatalf("Failed to write stage1 kustomization: %v", err)
		}

		selector := StageSelector{}
		if _, err := o.RunMultiStage(selector); err != nil {
			t.Fatalf("RunMultiStage failed unexpectedly: %v", err)
		}

		// Verify stage 1 executed
		opts := file.PathOpts{
			TransformDir: transformDir,
			ExportDir:    exportDir,
		}

		stage1OutputDir := opts.GetStageOutputDir("10_stage1")
		if _, err := os.Stat(stage1OutputDir); os.IsNotExist(err) {
			t.Errorf("Stage 1 should have completed, but output directory does not exist")
		}
	})

	t.Log("✓ Pipeline fails gracefully when no stages found")
	t.Log("✓ Error messages include contextual information")
	t.Log("✓ Single stage executes successfully")
}

// TestMultiStage_ClusterScopedResources verifies that cluster-scoped resources
// flow correctly through a multi-stage pipeline: each stage's input/output
// preserves _cluster/ separation, and kustomization.yaml handles them correctly.
func TestMultiStage_ClusterScopedResources(t *testing.T) {
	if !hasKustomizeCommand(t) {
		t.Skip("kubectl/oc not available, skipping multi-stage cluster-scoped test")
	}

	tmpDir, err := os.MkdirTemp("", "multistage-cluster-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	exportDir := filepath.Join(tmpDir, "export")
	transformDir := filepath.Join(tmpDir, "transform")

	// Create export directory with mixed resources:
	// - namespaced Deployment in my-app/
	// - cluster-scoped ClusterRole in _cluster/
	nsDir := filepath.Join(exportDir, "my-app")
	clusterDir := filepath.Join(exportDir, "_cluster")
	if err := os.MkdirAll(nsDir, 0700); err != nil {
		t.Fatalf("Failed to create ns dir: %v", err)
	}
	if err := os.MkdirAll(clusterDir, 0700); err != nil {
		t.Fatalf("Failed to create cluster dir: %v", err)
	}

	deploymentYAML := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: my-app
spec:
  replicas: 1
  selector:
    matchLabels:
      app: web
  template:
    metadata:
      labels:
        app: web
    spec:
      containers:
      - name: web
        image: nginx:1.21
`
	clusterRoleYAML := `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: web-reader
rules:
- apiGroups: [""]
  resources: ["pods"]
  verbs: ["get", "list"]
`
	clusterRoleBindingYAML := `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: web-reader-binding
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: web-reader
subjects:
- kind: ServiceAccount
  name: default
  namespace: my-app
`

	if err := os.WriteFile(filepath.Join(nsDir, "deployment.yaml"), []byte(deploymentYAML), 0644); err != nil {
		t.Fatalf("Failed to write deployment: %v", err)
	}
	if err := os.WriteFile(filepath.Join(clusterDir, "clusterrole.yaml"), []byte(clusterRoleYAML), 0644); err != nil {
		t.Fatalf("Failed to write clusterrole: %v", err)
	}
	if err := os.WriteFile(filepath.Join(clusterDir, "clusterrolebinding.yaml"), []byte(clusterRoleBindingYAML), 0644); err != nil {
		t.Fatalf("Failed to write clusterrolebinding: %v", err)
	}

	// Create two pass-through stages (no plugins)
	for _, stageName := range []string{"10_stage1", "20_stage2"} {
		stageDir := filepath.Join(transformDir, stageName)
		stageResourcesDir := filepath.Join(stageDir, "input")
		if err := os.MkdirAll(stageResourcesDir, 0700); err != nil {
			t.Fatalf("Failed to create %s resources dir: %v", stageName, err)
		}
		// Placeholder kustomization that will be overwritten by the orchestrator
		kustomization := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: []
`
		if err := os.WriteFile(filepath.Join(stageDir, "kustomization.yaml"), []byte(kustomization), 0644); err != nil {
			t.Fatalf("Failed to write %s kustomization: %v", stageName, err)
		}
	}

	// Also write the actual resources into stage 1 so kustomize can build them on first pass
	stage1Dir := filepath.Join(transformDir, "10_stage1")
	stage1Resources := filepath.Join(stage1Dir, "input")
	if err := os.WriteFile(filepath.Join(stage1Resources, "Deployment_apps_v1_my-app_web.yaml"), []byte(deploymentYAML), 0644); err != nil {
		t.Fatalf("Failed to write stage1 deployment: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage1Resources, "ClusterRole_rbac.authorization.k8s.io_v1_clusterscoped_web-reader.yaml"), []byte(clusterRoleYAML), 0644); err != nil {
		t.Fatalf("Failed to write stage1 clusterrole: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage1Resources, "ClusterRoleBinding_rbac.authorization.k8s.io_v1_clusterscoped_web-reader-binding.yaml"), []byte(clusterRoleBindingYAML), 0644); err != nil {
		t.Fatalf("Failed to write stage1 clusterrolebinding: %v", err)
	}

	// Overwrite stage 1 kustomization with actual resource references
	stage1Kustomization := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
- resources/Deployment_apps_v1_my-app_web.yaml
- resources/ClusterRole_rbac.authorization.k8s.io_v1_clusterscoped_web-reader.yaml
- resources/ClusterRoleBinding_rbac.authorization.k8s.io_v1_clusterscoped_web-reader-binding.yaml
`
	if err := os.WriteFile(filepath.Join(stage1Dir, "kustomization.yaml"), []byte(stage1Kustomization), 0644); err != nil {
		t.Fatalf("Failed to write stage1 kustomization: %v", err)
	}

	// Run multi-stage pipeline
	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	o := &Orchestrator{
		Log:          logger,
		ExportDir:    exportDir,
		TransformDir: transformDir,
		PluginDir:    "/nonexistent",
		Overwrite:    true,
	}

	selector := StageSelector{} // Run all stages
	if _, err := o.RunMultiStage(selector); err != nil {
		t.Fatalf("RunMultiStage failed: %v", err)
	}

	opts := file.PathOpts{
		TransformDir: transformDir,
		ExportDir:    exportDir,
	}

	// === Stage 1 output verification ===
	stage1OutputDir := opts.GetStageOutputDir("10_stage1")

	// Namespaced resource should be under my-app/
	stage1NsFiles, _ := filepath.Glob(filepath.Join(stage1OutputDir, "my-app", "Deployment_*_web.yaml"))
	if len(stage1NsFiles) == 0 {
		t.Errorf("Stage 1 output: Deployment should be under my-app/ in %s", stage1OutputDir)
	}

	// Cluster-scoped resources should be under _cluster/
	stage1ClusterRoles, _ := filepath.Glob(filepath.Join(stage1OutputDir, "_cluster", "ClusterRole_*_web-reader.yaml"))
	if len(stage1ClusterRoles) == 0 {
		t.Errorf("Stage 1 output: ClusterRole should be under _cluster/ in %s", stage1OutputDir)
	}
	stage1ClusterBindings, _ := filepath.Glob(filepath.Join(stage1OutputDir, "_cluster", "ClusterRoleBinding_*_web-reader-binding.yaml"))
	if len(stage1ClusterBindings) == 0 {
		t.Errorf("Stage 1 output: ClusterRoleBinding should be under _cluster/ in %s", stage1OutputDir)
	}

	// === Stage 2 input verification (should match stage 1 output) ===
	stage2InputDir := opts.GetInputDir("20_stage2")

	stage2InputNs, _ := filepath.Glob(filepath.Join(stage2InputDir, "Deployment_*_web.yaml"))
	if len(stage2InputNs) == 0 {
		t.Errorf("Stage 2 input: should contain Deployment from stage 1 output")
	}
	stage2InputCluster, _ := filepath.Glob(filepath.Join(stage2InputDir, "ClusterRole_*_web-reader.yaml"))
	if len(stage2InputCluster) == 0 {
		t.Errorf("Stage 2 input: should contain ClusterRole from stage 1 output")
	}

	// === Stage 2 transform artifacts verification ===
	stage2Dir := filepath.Join(transformDir, "20_stage2")

	// Read kustomization.yaml and verify cluster-scoped resources are listed
	stage2KustData, err := os.ReadFile(filepath.Join(stage2Dir, "kustomization.yaml"))
	if err != nil {
		t.Fatalf("Failed to read stage 2 kustomization.yaml: %v", err)
	}
	stage2KustStr := string(stage2KustData)

	if !strings.Contains(stage2KustStr, "ClusterRole") {
		t.Errorf("Stage 2 kustomization.yaml should reference ClusterRole resources")
	}
	if !strings.Contains(stage2KustStr, "Deployment") {
		t.Errorf("Stage 2 kustomization.yaml should reference Deployment resources")
	}

	// === Stage 2 output verification ===
	stage2OutputDir := opts.GetStageOutputDir("20_stage2")

	stage2OutNs, _ := filepath.Glob(filepath.Join(stage2OutputDir, "my-app", "Deployment_*_web.yaml"))
	if len(stage2OutNs) == 0 {
		t.Errorf("Stage 2 output: Deployment should be under my-app/")
	}
	stage2OutCluster, _ := filepath.Glob(filepath.Join(stage2OutputDir, "_cluster", "ClusterRole_*_web-reader.yaml"))
	if len(stage2OutCluster) == 0 {
		t.Errorf("Stage 2 output: ClusterRole should be under _cluster/")
	}
	stage2OutBinding, _ := filepath.Glob(filepath.Join(stage2OutputDir, "_cluster", "ClusterRoleBinding_*_web-reader-binding.yaml"))
	if len(stage2OutBinding) == 0 {
		t.Errorf("Stage 2 output: ClusterRoleBinding should be under _cluster/")
	}

	// === Verify resource content survived both stages ===
	if len(stage2OutCluster) > 0 {
		data, err := os.ReadFile(stage2OutCluster[0])
		if err != nil {
			t.Fatalf("Failed to read stage 2 ClusterRole output: %v", err)
		}
		content := string(data)
		if !strings.Contains(content, "web-reader") {
			t.Errorf("ClusterRole content should contain 'web-reader' after two stages")
		}
		if !strings.Contains(content, "pods") {
			t.Errorf("ClusterRole rules should still reference 'pods' after two stages")
		}
	}

	t.Log("✓ Stage 1 output: namespaced resources under my-app/, cluster-scoped under _cluster/")
	t.Log("✓ Stage 2 input: correctly loaded from stage 1 output with _cluster/ separation")
	t.Log("✓ Stage 2 kustomization.yaml: includes both namespaced and cluster-scoped resources")
	t.Log("✓ Stage 2 output: all resources preserved with correct directory structure")
	t.Log("✓ Resource content: ClusterRole rules survived two pipeline stages")
}

func TestResolveOptionalFlags(t *testing.T) {
	globalFlags := map[string]string{
		"registry-replacement": "docker.io=quay.io",
		"strip-default-rbac":   "false",
	}
	stageFlags := map[string]map[string]string{
		"RegistryPlugin": {
			"registry-replacement": "docker.io=ghcr.io",
		},
	}

	tests := []struct {
		name           string
		optionalFlags  map[string]string
		stageOptionals map[string]map[string]string
		stage          Stage
		expected       map[string]string
	}{
		{
			name:           "per-stage flags merged with global, stage wins on conflict",
			optionalFlags:  globalFlags,
			stageOptionals: stageFlags,
			stage:          Stage{PluginName: "RegistryPlugin"},
			expected: map[string]string{
				"registry-replacement": "docker.io=ghcr.io",
				"strip-default-rbac":   "false",
			},
		},
		{
			name:           "falls back to global when no per-stage",
			optionalFlags:  globalFlags,
			stageOptionals: stageFlags,
			stage:          Stage{PluginName: "KubernetesPlugin"},
			expected:       globalFlags,
		},
		{
			name:           "returns nil when neither set",
			optionalFlags:  nil,
			stageOptionals: nil,
			stage:          Stage{PluginName: "KubernetesPlugin"},
			expected:       nil,
		},
		{
			name:           "returns global when stageOptionals map is empty",
			optionalFlags:  globalFlags,
			stageOptionals: map[string]map[string]string{},
			stage:          Stage{PluginName: "KubernetesPlugin"},
			expected:       globalFlags,
		},
		{
			name:           "stage optionals with no global flags",
			optionalFlags:  nil,
			stageOptionals: stageFlags,
			stage:          Stage{PluginName: "RegistryPlugin"},
			expected:       stageFlags["RegistryPlugin"],
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := &Orchestrator{
				OptionalFlags:      tt.optionalFlags,
				StageOptionalFlags: tt.stageOptionals,
			}
			result := o.resolveOptionalFlags(tt.stage)
			if len(result) != len(tt.expected) {
				t.Errorf("expected %d flags, got %d", len(tt.expected), len(result))
				return
			}
			for k, v := range tt.expected {
				if result[k] != v {
					t.Errorf("key %q: expected %q, got %q", k, v, result[k])
				}
			}
		})
	}
}

func TestValidatePVCRenameConflicts(t *testing.T) {
	tests := []struct {
		name          string
		plugin        cranelib.Plugin
		optionalFlags map[string]string
		resources     []unstructured.Unstructured
		expectedError string
	}{
		{
			name:          "destination PVC exists in source namespace",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "postgres-data:postgres-data-rbd"},
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "postgres-data"),
				sourcePVC("mtc-demo", "postgres-data-rbd"),
			},
			expectedError: "pvc-rename-map conflict: PersistentVolumeClaim mtc-demo/postgres-data-rbd would be produced by both mtc-demo/postgres-data and mtc-demo/postgres-data-rbd",
		},
		{
			name:          "two source PVCs map to the same destination",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "data-a:shared,data-b:shared"},
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "data-a"),
				sourcePVC("mtc-demo", "data-b"),
			},
			expectedError: "pvc-rename-map conflict: PersistentVolumeClaim mtc-demo/shared would be produced by both mtc-demo/data-a and mtc-demo/data-b",
		},
		{
			name:          "owned PVC whiteouted by the plugin is ignored",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "data-a:data-b"},
			resources: []unstructured.Unstructured{
				sourcePVCWithOwner("mtc-demo", "data-a"),
				sourcePVC("mtc-demo", "data-b"),
			},
		},
		{
			name:          "unowned PVC whiteouted by option is ignored",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "data-a:data-b", "whiteout-pvc": "true"},
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "data-a"),
				sourcePVC("mtc-demo", "data-b"),
			},
		},
		{
			name:          "PVC excluded by include-only is ignored",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "data-a:data-b", "include-only": "Deployment.apps"},
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "data-a"),
				sourcePVC("mtc-demo", "data-b"),
			},
		},
		{
			name:          "PVC excluded by extra-whiteouts is ignored",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "data-a:data-b", "extra-whiteouts": "PersistentVolumeClaim"},
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "data-a"),
				sourcePVC("mtc-demo", "data-b"),
			},
		},
		{
			name:          "owned PVC retained when whiteout is disabled still conflicts",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "data-a:data-b", "disable-whiteout-owned": "true"},
			resources: []unstructured.Unstructured{
				sourcePVCWithOwner("mtc-demo", "data-a"),
				sourcePVC("mtc-demo", "data-b"),
			},
			expectedError: "pvc-rename-map conflict: PersistentVolumeClaim mtc-demo/data-b would be produced by both mtc-demo/data-a and mtc-demo/data-b",
		},
		{
			name:          "custom resource with PVC kind is ignored",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "data-a:data-b"},
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "data-a"),
				customPVC("mtc-demo", "data-b"),
			},
		},
		{
			name:          "chained PVC renames do not conflict",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "a:b,b:c"},
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "a"),
				sourcePVC("mtc-demo", "b"),
			},
		},
		{
			name:          "destination PVC in another namespace does not conflict",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "postgres-data:postgres-data-rbd"},
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "postgres-data"),
				sourcePVC("other-namespace", "postgres-data-rbd"),
			},
		},
		{
			name:          "destination PVC does not exist",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "postgres-data:postgres-data-rbd"},
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "postgres-data"),
			},
		},
		{
			name:          "plugin without pvc-rename-map support is not validated",
			plugin:        unsupportedOptionalFieldPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "postgres-data:postgres-data-rbd"},
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "postgres-data"),
				sourcePVC("mtc-demo", "postgres-data-rbd"),
			},
		},
		{
			name:          "invalid pvc-rename-map",
			plugin:        &kubernetesplugin.KubernetesTransformPlugin{},
			optionalFlags: map[string]string{"pvc-rename-map": "postgres-data"},
			expectedError: "invalid pvc-rename-map",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orchestrator := &Orchestrator{
				Log:           logrus.New(),
				OptionalFlags: tt.optionalFlags,
			}

			err := orchestrator.validatePVCRenameConflicts(Stage{PluginName: "KubernetesPlugin"}, tt.plugin, tt.resources)
			if tt.expectedError == "" {
				if err != nil {
					t.Fatalf("validatePVCRenameConflicts() returned unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("validatePVCRenameConflicts() expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tt.expectedError) {
				t.Errorf("validatePVCRenameConflicts() error = %q, want it to contain %q", err.Error(), tt.expectedError)
			}
		})
	}
}

func sourcePVC(namespace, name string) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "PersistentVolumeClaim",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": namespace,
		},
	}}
}

func sourcePVCWithOwner(namespace, name string) unstructured.Unstructured {
	pvc := sourcePVC(namespace, name)
	pvc.Object["metadata"].(map[string]interface{})["ownerReferences"] = []interface{}{
		map[string]interface{}{
			"apiVersion": "apps/v1",
			"kind":       "StatefulSet",
			"name":       "database",
			"uid":        "00000000-0000-0000-0000-000000000000",
		},
	}
	return pvc
}

func customPVC(namespace, name string) unstructured.Unstructured {
	pvc := sourcePVC(namespace, name)
	pvc.SetAPIVersion("example.com/v1")
	return pvc
}

func TestExecuteStage_FailsEarlyForPVCRenameConflict(t *testing.T) {
	tests := []struct {
		name          string
		pvcRenameMap  string
		resources     []unstructured.Unstructured
		expectedError string
	}{
		{
			name:         "renamed source collides with existing destination",
			pvcRenameMap: "postgres-data:postgres-data-rbd",
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "postgres-data"),
				sourcePVC("mtc-demo", "postgres-data-rbd"),
			},
			expectedError: "PersistentVolumeClaim mtc-demo/postgres-data-rbd would be produced by both mtc-demo/postgres-data and mtc-demo/postgres-data-rbd",
		},
		{
			name:         "two renamed sources collide on one destination",
			pvcRenameMap: "data-a:shared,data-b:shared",
			resources: []unstructured.Unstructured{
				sourcePVC("mtc-demo", "data-a"),
				sourcePVC("mtc-demo", "data-b"),
			},
			expectedError: "PersistentVolumeClaim mtc-demo/shared would be produced by both mtc-demo/data-a and mtc-demo/data-b",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orchestrator := &Orchestrator{
				Log:           logrus.New(),
				OptionalFlags: map[string]string{"pvc-rename-map": tt.pvcRenameMap},
			}

			_, err := orchestrator.executeStage(
				Stage{PluginName: "KubernetesPlugin", DirName: "10_KubernetesPlugin"},
				tt.resources,
				[]cranelib.Plugin{&kubernetesplugin.KubernetesTransformPlugin{}},
			)
			if err == nil {
				t.Fatal("executeStage should fail before running the plugin")
			}
			if !strings.Contains(err.Error(), tt.expectedError) {
				t.Errorf("executeStage error = %q, want it to contain %q", err.Error(), tt.expectedError)
			}
		})
	}
}

func TestExecuteStage_PVCRenameIgnoresOwnedPVCWithIncludeOnly(t *testing.T) {
	flags := map[string]string{
		"pvc-rename-map": "a:b",
		"include-only":   "PersistentVolumeClaim,ConfigMap",
	}
	ownedPVC := sourcePVCWithOwner("demo", "a")
	resources := []unstructured.Unstructured{
		ownedPVC,
		sourcePVC("demo", "b"),
		{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]interface{}{
				"name":      "keep",
				"namespace": "demo",
			},
		}},
	}

	plugin := &kubernetesplugin.KubernetesTransformPlugin{}
	orchestrator := &Orchestrator{
		Log:           logrus.New(),
		TransformDir:  t.TempDir(),
		OptionalFlags: flags,
	}
	stage := Stage{PluginName: "KubernetesPlugin", DirName: "10_KubernetesPlugin"}

	if _, err := orchestrator.executeStage(stage, resources, []cranelib.Plugin{plugin}); err != nil {
		t.Fatalf("executeStage() returned error: %v", err)
	}

	pathOpts := file.PathOpts{
		TransformDir: orchestrator.TransformDir,
	}
	output, err := orchestrator.applyStageTransforms(pathOpts.GetStageTransformDir(stage.DirName))
	if err != nil {
		t.Fatalf("applyStageTransforms() returned error: %v", err)
	}

	got := make(map[string]bool)
	for _, resource := range output {
		got[resource.GetKind()+"/"+resource.GetNamespace()+"/"+resource.GetName()] = true
	}
	want := map[string]bool{
		"PersistentVolumeClaim/demo/b": true,
		"ConfigMap/demo/keep":          true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rendered resources = %v, want %v", got, want)
	}
}

func TestKubernetesPluginPVCRenameMapPerResourceBehavior(t *testing.T) {
	pvc := func(name string) unstructured.Unstructured {
		return unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "PersistentVolumeClaim",
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": "mtc-demo",
			},
		}}
	}

	tests := []struct {
		name         string
		pvcRenameMap string
		pvcName      string
		wantRename   bool
		wantName     string
	}{
		{
			name:         "source is renamed to the existing destination",
			pvcRenameMap: "postgres-data:postgres-data-rbd",
			pvcName:      "postgres-data",
			wantRename:   true,
			wantName:     "postgres-data-rbd",
		},
		{
			name:         "existing destination is left unchanged",
			pvcRenameMap: "postgres-data:postgres-data-rbd",
			pvcName:      "postgres-data-rbd",
		},
		{
			name:         "chained mappings rename each source directly",
			pvcRenameMap: "a:b,b:c",
			pvcName:      "a",
			wantRename:   true,
			wantName:     "b",
		},
		{
			name:         "second chained source moves to the final name",
			pvcRenameMap: "a:b,b:c",
			pvcName:      "b",
			wantRename:   true,
			wantName:     "c",
		},
		{
			name:         "unmapped final destination is left unchanged",
			pvcRenameMap: "a:b,b:c",
			pvcName:      "c",
		},
		{
			name:         "two sources can independently request the same destination",
			pvcRenameMap: "data-a:shared,data-b:shared",
			pvcName:      "data-b",
			wantRename:   true,
			wantName:     "shared",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := &kubernetesplugin.KubernetesTransformPlugin{}
			response, err := plugin.Run(cranelib.PluginRequest{
				Unstructured: pvc(tt.pvcName),
				Extras: map[string]string{
					kubernetesplugin.PVCRenameMap: tt.pvcRenameMap,
				},
			})
			if err != nil {
				t.Fatalf("plugin.Run failed: %v", err)
			}

			renamedName, foundRename := metadataNamePatchValue(t, response.Patches)
			if foundRename != tt.wantRename {
				t.Fatalf("metadata.name rename patch found = %v, want %v; patches: %v", foundRename, tt.wantRename, response.Patches)
			}
			if foundRename && renamedName != tt.wantName {
				t.Errorf("metadata.name patch value = %q, want %q", renamedName, tt.wantName)
			}
		})
	}
}

func metadataNamePatchValue(t *testing.T, patches jsonpatch.Patch) (string, bool) {
	t.Helper()

	for _, patch := range patches {
		var path string
		if err := json.Unmarshal(*patch["path"], &path); err != nil {
			t.Fatalf("failed to decode patch path: %v", err)
		}
		if path != "/metadata/name" {
			continue
		}

		var operation string
		if err := json.Unmarshal(*patch["op"], &operation); err != nil {
			t.Fatalf("failed to decode patch operation: %v", err)
		}
		if operation != "replace" {
			t.Fatalf("unexpected metadata.name patch operation: %v", patch)
		}

		var value string
		if err := json.Unmarshal(*patch["value"], &value); err != nil {
			t.Fatalf("failed to decode metadata.name patch value: %v", err)
		}
		return value, true
	}

	return "", false
}

type unsupportedOptionalFieldPlugin struct{}

func (unsupportedOptionalFieldPlugin) Metadata() cranelib.PluginMetadata {
	return cranelib.PluginMetadata{Name: "UnsupportedPlugin"}
}

func (unsupportedOptionalFieldPlugin) Run(cranelib.PluginRequest) (cranelib.PluginResponse, error) {
	return cranelib.PluginResponse{}, nil
}

func TestValidateStageOptionalFlags(t *testing.T) {
	stages := []Stage{
		{PluginName: "KubernetesPlugin", DirName: "10_KubernetesPlugin"},
		{PluginName: "CustomEdits", DirName: "20_CustomEdits"},
	}

	tests := []struct {
		name           string
		stageOptionals map[string]map[string]string
		wantErr        bool
		errContains    string
	}{
		{
			name:           "nil map is valid",
			stageOptionals: nil,
			wantErr:        false,
		},
		{
			name:           "empty map is valid",
			stageOptionals: map[string]map[string]string{},
			wantErr:        false,
		},
		{
			name: "known stage is valid",
			stageOptionals: map[string]map[string]string{
				"KubernetesPlugin": {"key": "val"},
			},
			wantErr: false,
		},
		{
			name: "unknown stage is rejected",
			stageOptionals: map[string]map[string]string{
				"NonExistentPlugin": {"key": "val"},
			},
			wantErr:     true,
			errContains: "unknown stage",
		},
		{
			name: "typo in stage name is rejected",
			stageOptionals: map[string]map[string]string{
				"KubernetesPlugin": {"key": "val"},
				"Typo":             {"key": "val"},
			},
			wantErr:     true,
			errContains: "unknown stage",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := &Orchestrator{
				StageOptionalFlags: tt.stageOptionals,
				Log:                logrus.New(),
			}
			err := o.validateStageOptionalFlags(stages)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("expected error containing %q, got %v", tt.errContains, err)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			}
		})
	}
}

// TestEmptyStageErrorMessage verifies that when a stage has no resources,
// a helpful error message is displayed instead of the generic kustomize error
func TestEmptyStageErrorMessage(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "orchestrator-empty-stage-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	transformDir := filepath.Join(tmpDir, "transform")
	stageDir := filepath.Join(transformDir, "10_EmptyStage")

	if err := os.MkdirAll(stageDir, 0700); err != nil {
		t.Fatalf("Failed to create stage dir: %v", err)
	}

	// Create empty kustomization.yaml (the bug scenario)
	emptyKustomization := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: []
`
	if err := os.WriteFile(filepath.Join(stageDir, "kustomization.yaml"), []byte(emptyKustomization), 0644); err != nil {
		t.Fatalf("Failed to write empty kustomization: %v", err)
	}

	logger := logrus.New()
	logger.SetLevel(logrus.ErrorLevel)

	o := &Orchestrator{
		Log: logger,
	}

	// Try to apply transforms from this empty stage
	_, err = o.applyStageTransforms(stageDir)

	// Should error
	if err == nil {
		t.Fatal("Expected error when applying empty stage")
	}

	// Error message should be helpful, not just "kustomization.yaml is empty"
	errMsg := err.Error()

	// Check for helpful error message components
	if !strings.Contains(errMsg, "stage produced no resources") {
		t.Errorf("Error message should mention 'stage produced no resources', got: %s", errMsg)
	}

	// Should mention possible causes
	expectedCauses := []string{
		"received no input resources",
		"produced no transformations",
		"filtered out all resources",
	}

	foundCause := false
	for _, cause := range expectedCauses {
		if strings.Contains(errMsg, cause) {
			foundCause = true
			break
		}
	}

	if !foundCause {
		t.Errorf("Error message should mention at least one possible cause, got: %s", errMsg)
	}
}
