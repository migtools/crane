package apply

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/konveyor/crane/internal/flags"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	genericclioptions "k8s.io/cli-runtime/pkg/genericclioptions"
)

const minimalPod = `apiVersion: v1
kind: Pod
metadata:
  name: test-pod
  namespace: test-ns
spec:
  containers:
  - name: app
    image: nginx
`

// newTestOptions builds an Options ready for run() with stderr captured in errOut.
func newTestOptions(transformDir, outputDir string, errOut io.Writer) *Options {
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	return &Options{
		log: logger,
		Flags: Flags{
			TransformDir: transformDir,
			OutputDir:    outputDir,
		},
		IOStreams: genericclioptions.IOStreams{
			In:     os.Stdin,
			Out:    os.Stdout,
			ErrOut: errOut,
		},
	}
}

// makeStage creates a kustomize stage directory containing one resource YAML file.
func makeStage(t *testing.T, transformDir, stageName, resourceYAML string) {
	t.Helper()
	stageDir := filepath.Join(transformDir, stageName)
	if err := os.MkdirAll(stageDir, 0700); err != nil {
		t.Fatal(err)
	}
	kustomization := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n- resource.yaml\n"
	if err := os.WriteFile(filepath.Join(stageDir, "kustomization.yaml"), []byte(kustomization), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "resource.yaml"), []byte(resourceYAML), 0644); err != nil {
		t.Fatal(err)
	}
}

// --- Restored original tests ---

func TestValidate(t *testing.T) {
	tests := []struct {
		name            string
		requestedStages []string
		wantError       bool
	}{
		{name: "no stages - valid", requestedStages: []string{}, wantError: false},
		{name: "valid stage directory name", requestedStages: []string{"10_KubernetesPlugin"}, wantError: false},
		{name: "multiple valid stages", requestedStages: []string{"10_KubernetesPlugin", "20_OpenshiftPlugin"}, wantError: false},
		{name: "plugin name without prefix - valid (will be resolved)", requestedStages: []string{"KubernetesPlugin"}, wantError: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			transformDir := filepath.Join(tempDir, "transform")
			if err := os.MkdirAll(transformDir, 0755); err != nil {
				t.Fatalf("failed to create transform dir: %v", err)
			}
			o := &Options{
				RequestedStages: tt.requestedStages,
				Flags:           Flags{TransformDir: transformDir},
			}
			err := o.Validate()
			if tt.wantError && err == nil {
				t.Errorf("Validate() expected error but got none")
			} else if !tt.wantError && err != nil {
				t.Errorf("Validate() unexpected error: %v", err)
			}
		})
	}
}

func TestComplete(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantStages []string
	}{
		{name: "no args", args: []string{}, wantStages: []string{}},
		{name: "single stage", args: []string{"10_KubernetesPlugin"}, wantStages: []string{"10_KubernetesPlugin"}},
		{name: "multiple stages", args: []string{"10_KubernetesPlugin", "20_OpenshiftPlugin"}, wantStages: []string{"10_KubernetesPlugin", "20_OpenshiftPlugin"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gf := &flags.GlobalFlags{}
			o := &Options{
				log:         logrus.StandardLogger(),
				globalFlags: gf,
			}
			err := o.Complete(&cobra.Command{}, tt.args)
			if err != nil {
				t.Errorf("Complete() unexpected error: %v", err)
			}
			if len(o.RequestedStages) != len(tt.wantStages) {
				t.Errorf("RequestedStages length: got %v, want %v", len(o.RequestedStages), len(tt.wantStages))
			}
			for i, stage := range o.RequestedStages {
				if stage != tt.wantStages[i] {
					t.Errorf("RequestedStages[%d]: got %v, want %v", i, stage, tt.wantStages[i])
				}
			}
		})
	}
}

func TestRun_UnresolvedStagesError(t *testing.T) {
	tempDir := t.TempDir()
	transformDir := filepath.Join(tempDir, "transform")
	outputDir := filepath.Join(tempDir, "output")

	if err := os.MkdirAll(transformDir, 0755); err != nil {
		t.Fatalf("failed to create transform dir: %v", err)
	}
	existingStageDir := filepath.Join(transformDir, "10_KubernetesPlugin")
	if err := os.MkdirAll(existingStageDir, 0755); err != nil {
		t.Fatalf("failed to create stage dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(existingStageDir, "kustomization.yaml"), []byte("resources: []\n"), 0644); err != nil {
		t.Fatalf("failed to create kustomization.yaml: %v", err)
	}

	gf := &flags.GlobalFlags{}
	tests := []struct {
		name            string
		requestedStages []string
		expectError     bool
		errorContains   string
	}{
		{name: "valid stage - no error", requestedStages: []string{"10_KubernetesPlugin"}, expectError: false},
		{name: "valid plugin name - no error", requestedStages: []string{"KubernetesPlugin"}, expectError: false},
		{name: "typo in stage name - error", requestedStages: []string{"TypoStage"}, expectError: true, errorContains: "not found"},
		{name: "one valid one invalid - error", requestedStages: []string{"KubernetesPlugin", "TypoStage"}, expectError: true, errorContains: "TypoStage"},
		{name: "multiple invalid - error lists all", requestedStages: []string{"InvalidOne", "InvalidTwo"}, expectError: true, errorContains: "InvalidOne"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := &Options{
				cobraGlobalFlags: gf,
				globalFlags:      gf,
				log:              logrus.StandardLogger(),
				Flags: Flags{
					TransformDir: transformDir,
					OutputDir:    outputDir,
					Overwrite:    true,
				},
				RequestedStages: tt.requestedStages,
				IOStreams: genericclioptions.IOStreams{
					In:     os.Stdin,
					Out:    os.Stdout,
					ErrOut: io.Discard,
				},
			}
			err := o.run()
			if tt.expectError {
				if err == nil {
					t.Errorf("expected error but got none")
					return
				}
				if !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("error should contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
			}
		})
	}
}

func TestValidate_TransformDir(t *testing.T) {
	tmpDir := t.TempDir()
	validDir := filepath.Join(tmpDir, "transform")
	if err := os.MkdirAll(validDir, 0o755); err != nil {
		t.Fatalf("failed to create valid dir: %v", err)
	}
	filePath := filepath.Join(tmpDir, "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatalf("failed to create file fixture: %v", err)
	}

	tests := []struct {
		name         string
		transformDir string
		wantErrPart  string
	}{
		{name: "missing transform-dir", transformDir: filepath.Join(tmpDir, "missing"), wantErrPart: "does not exist"},
		{name: "transform-dir is file", transformDir: filePath, wantErrPart: "is not a directory"},
		{name: "valid transform-dir", transformDir: validDir, wantErrPart: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := &Options{
				log:   logrus.StandardLogger(),
				Flags: Flags{TransformDir: tt.transformDir},
			}
			err := o.Validate()
			if tt.wantErrPart == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErrPart)
			}
			if !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Fatalf("expected error containing %q, got %v", tt.wantErrPart, err)
			}
		})
	}
}

func TestValidate_MissingTransformDir_DoesNotCreateOutputDir(t *testing.T) {
	tmpDir := t.TempDir()
	missingTransformDir := filepath.Join(tmpDir, "missing-transform")
	outputDir := filepath.Join(tmpDir, "output")

	o := &Options{
		log:   logrus.StandardLogger(),
		Flags: Flags{TransformDir: missingTransformDir, OutputDir: outputDir},
	}

	err := o.Validate()
	if err == nil {
		t.Fatalf("expected validate to fail for missing transform-dir")
	}
	if !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("expected missing transform-dir error, got %v", err)
	}
	if _, statErr := os.Stat(outputDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected output dir to not exist after validation failure, got stat err: %v", statErr)
	}
}

// --- New observability tests ---

// TestRunCommandOutput verifies that a successful run writes banner, three phases,
// Summary, and Done. to stderr.
func TestRunCommandOutput(t *testing.T) {
	tmpDir := t.TempDir()
	transformDir := filepath.Join(tmpDir, "transform")
	outputDir := filepath.Join(tmpDir, "output")

	makeStage(t, transformDir, "10_TestPlugin", minimalPod)

	var errBuf bytes.Buffer
	o := newTestOptions(transformDir, outputDir, &errBuf)

	if err := o.run(); err != nil {
		t.Fatalf("run() failed: %v", err)
	}

	out := errBuf.String()
	for _, want := range []string{
		"crane apply", "transform-dir:", "output-dir:", "mode:", "10_TestPlugin",
		"[1/3]", "[2/3]", "[3/3]",
		"Summary", "output:", "resources dir:", "resources written:", "duration:", "Done.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stderr missing %q\nfull output:\n%s", want, out)
		}
	}
}

// TestRunLastStageSelected verifies that when multiple stages exist, only the final
// selected stage is built and named in the banner.
func TestRunLastStageSelected(t *testing.T) {
	tmpDir := t.TempDir()
	transformDir := filepath.Join(tmpDir, "transform")
	outputDir := filepath.Join(tmpDir, "output")

	makeStage(t, transformDir, "10_First", minimalPod)
	secondPod := strings.ReplaceAll(minimalPod, "test-pod", "second-pod")
	makeStage(t, transformDir, "20_Second", secondPod)

	var errBuf bytes.Buffer
	o := newTestOptions(transformDir, outputDir, &errBuf)

	if err := o.run(); err != nil {
		t.Fatalf("run() failed: %v", err)
	}

	out := errBuf.String()
	if !strings.Contains(out, "final selected stage → 20_Second") {
		t.Errorf("mode line should name 20_Second as final stage\nfull output:\n%s", out)
	}
	matches, _ := filepath.Glob(filepath.Join(outputDir, "resources", "test-ns", "Pod_*_second-pod.yaml"))
	if len(matches) == 0 {
		t.Error("output should contain second-pod from final stage 20_Second")
	}
}

// TestRunFailure_NoDone verifies that a kustomize build failure returns an error
// and does not print Done. to stderr.
func TestRunFailure_NoDone(t *testing.T) {
	tmpDir := t.TempDir()
	transformDir := filepath.Join(tmpDir, "transform")
	outputDir := filepath.Join(tmpDir, "output")

	stageDir := filepath.Join(transformDir, "10_BadStage")
	if err := os.MkdirAll(stageDir, 0700); err != nil {
		t.Fatal(err)
	}
	brokenKustomization := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n- nonexistent.yaml\n"
	if err := os.WriteFile(filepath.Join(stageDir, "kustomization.yaml"), []byte(brokenKustomization), 0644); err != nil {
		t.Fatal(err)
	}

	var errBuf bytes.Buffer
	o := newTestOptions(transformDir, outputDir, &errBuf)

	if err := o.run(); err == nil {
		t.Fatal("run() should have returned an error for a broken kustomization")
	}
	if strings.Contains(errBuf.String(), "Done.") {
		t.Errorf("Done. must not appear on failure\nfull output:\n%s", errBuf.String())
	}
}
