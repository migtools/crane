package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/konveyor/crane/e2e-tests/config"
	. "github.com/konveyor/crane/e2e-tests/framework"
	"github.com/konveyor/crane/e2e-tests/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

const batchStatsNamespace = "buildconfig-batch"

// batchStatsFixtures is the known-mix input set: every fixture maps to exactly
// one expected conversion outcome, and the counts per outcome are asserted by
// the test.
var batchStatsFixtures = []string{
	"BuildConfig_build.openshift.io_v1_buildconfig-batch_webapp-1.yaml",   // converted
	"BuildConfig_build.openshift.io_v1_buildconfig-batch_webapp-2.yaml",   // converted
	"BuildConfig_build.openshift.io_v1_buildconfig-batch_webapp-3.yaml",   // converted
	"BuildConfig_build.openshift.io_v1_buildconfig-batch_api-warn.yaml",   // converted-with-warnings
	"BuildConfig_build.openshift.io_v1_buildconfig-batch_custom-job.yaml", // skipped
	"BuildConfig_build.openshift.io_v1_buildconfig-batch_no-output.yaml",  // skipped
	"BuildConfig_build.openshift.io_v1_buildconfig-batch_broken.yaml",     // failed
}

// outcomeMeta is the minimal annotation record the test counts independently
// of the plugin's --report mode.
type outcomeMeta struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Metadata   struct {
		Annotations map[string]string `yaml:"annotations"`
	} `yaml:"metadata"`
}

// countOutcomes walks a crane apply output directory and tallies the
// buildconfig-to-shipwright/conversion-outcome annotations, mirroring the
// record the plugin stamps during transform.
func countOutcomes(outputDir string) map[string]int {
	counts := map[string]int{}
	resourcesDir := filepath.Join(outputDir, "resources")
	_, statErr := os.Stat(resourcesDir)
	Expect(statErr).NotTo(HaveOccurred(), "apply output must contain a resources/ tree")

	err := filepath.Walk(resourcesDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() || (!strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml")) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var meta outcomeMeta
		if err := yaml.Unmarshal(data, &meta); err != nil {
			return err
		}
		if meta.Kind != "Build" && meta.Kind != "BuildConfig" {
			return nil
		}
		outcome, ok := meta.Metadata.Annotations["buildconfig-to-shipwright/conversion-outcome"]
		if !ok {
			return nil
		}
		counts[outcome]++
		return nil
	})
	Expect(err).NotTo(HaveOccurred())
	return counts
}

var _ = Describe("BuildConfig batch conversion stats", func() {
	It("[MTA-927] Batch stats summary output", Label("tier0", "shipwright"), func() {
		Expect(config.PluginDir).NotTo(BeEmpty(), "requires --plugin-dir from the dedicated shipwright CI job")

		paths, err := NewScenarioPaths("buildconfig-batch-stats-*")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			Expect(os.RemoveAll(paths.TempDir)).To(Succeed())
		})

		By("Preparing a synthetic export tree with a known mix of conversion outcomes")
		exportNSDir := filepath.Join(paths.ExportDir, "resources", batchStatsNamespace)
		Expect(os.MkdirAll(exportNSDir, 0o755)).To(Succeed())
		for _, fixture := range batchStatsFixtures {
			content, err := utils.ReadTestdataFile(filepath.Join("buildconfig-conversion", fixture))
			Expect(err).NotTo(HaveOccurred(), "fixture %s", fixture)
			Expect(os.WriteFile(filepath.Join(exportNSDir, fixture), []byte(content), 0o644)).To(Succeed())
		}

		runner := CraneRunner{
			Bin:           config.CraneBin,
			SourceContext: config.SourceContext,
			WorkDir:       paths.TempDir,
		}

		By("Running the offline transform and apply pipeline")
		Expect(runner.Transform(TransformOptions{
			ExportDir:    paths.ExportDir,
			TransformDir: paths.TransformDir,
			PluginDir:    config.PluginDir,
			// The OpenShift plugin whiteouts any resource with kind "Build"
			// regardless of API group (crane-plugin-openshift#38), which would
			// delete the generated Builds. These tests target the BuildConfig
			// plugin in isolation; drop the skip once the fix is released.
			SkipPlugins: []string{"OpenShiftPlugin"},
		})).To(Succeed())
		Expect(runner.Apply(ApplyOptions{
			TransformDir: paths.TransformDir,
			OutputDir:    paths.OutputDir,
		})).To(Succeed())

		By("Counting the per-BuildConfig outcomes in the apply output")
		counts := countOutcomes(paths.OutputDir)
		// The known mix: 3 converted, 1 converted-with-warnings, 2 skipped, 1 failed.
		Expect(counts["converted"]).To(Equal(3), "clean fixtures must convert without warnings")
		Expect(counts["converted-with-warnings"]).To(Equal(1))
		Expect(counts["skipped"]).To(Equal(2))
		Expect(counts["failed"]).To(Equal(1))

		By("Running the plugin's --report against the apply output")
		pluginBin := filepath.Join(config.PluginDir, "crane-plugin-buildconfig-to-builds")
		cmd := exec.Command(pluginBin, "--report", paths.OutputDir)
		reportBytes, err := cmd.Output() // summary on stdout; warnings go to stderr
		Expect(err).NotTo(HaveOccurred(),
			"--report failed; the plugin binary must include the batch summary feature (crane-plugin-buildconfig-to-builds#105)")

		want := fmt.Sprintf("BuildConfig conversion summary: %d converted, %d converted-with-warnings, %d skipped, %d failed\n",
			counts["converted"], counts["converted-with-warnings"], counts["skipped"], counts["failed"])
		Expect(string(reportBytes)).To(Equal(want),
			"the report must match the outcomes actually present in the apply output")
	})
})
