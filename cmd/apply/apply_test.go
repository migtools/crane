package apply

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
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
		"crane apply",
		"transform-dir:",
		"output-dir:",
		"mode:",
		"10_TestPlugin",
		"[1/3]",
		"[2/3]",
		"[3/3]",
		"Summary",
		"output:",
		"resources dir:",
		"resources written:",
		"duration:",
		"Done.",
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

	// Resources from 20_Second must exist in output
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

	// kustomization.yaml references a file that does not exist — krusty will error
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
