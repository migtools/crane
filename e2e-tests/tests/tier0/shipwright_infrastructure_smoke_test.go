package e2e

import (
	"os"
	"path/filepath"

	"github.com/konveyor/crane/e2e-tests/config"
	. "github.com/konveyor/crane/e2e-tests/framework"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Shipwright infrastructure", func() {
	It("Shipwright CI infrastructure is ready", Label("tier0", "shipwright"), func() {
		const namespace = "shipwright-smoke"

		scenario := NewMigrationScenario(
			"shipwright-smoke",
			namespace,
			config.K8sDeployBin,
			config.CraneBin,
			config.SourceContext,
			config.TargetContext,
		)

		By("Verifying the fake BuildConfig CRD exists on the source cluster")
		out, err := scenario.KubectlSrc.Run("get", "crd", "buildconfigs.build.openshift.io", "-o", "name")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("buildconfigs.build.openshift.io"))

		By("Verifying Tekton and Shipwright CRDs exist on the target cluster")
		for _, crd := range []string{
			"taskruns.tekton.dev",
			"pipelineruns.tekton.dev",
			"builds.shipwright.io",
			"buildruns.shipwright.io",
			"buildstrategies.shipwright.io",
			"clusterbuildstrategies.shipwright.io",
		} {
			_, err := scenario.KubectlTgt.Run("get", "crd", crd, "-o", "name")
			Expect(err).NotTo(HaveOccurred(), "CRD %s is not installed on the target cluster", crd)
		}

		By("Verifying the buildah ClusterBuildStrategy exists")
		out, err = scenario.KubectlTgt.Run("get", "clusterbuildstrategy", "buildah", "-o", "name")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("buildah"))

		By("Verifying the BuildConfig-to-Shipwright plugin was built")
		Expect(config.PluginDir).NotTo(BeEmpty(), "shipwright smoke test requires --plugin-dir from the dedicated CI job")
		pluginPath := filepath.Join(config.PluginDir, "crane-plugin-buildconfig-to-builds")
		_, err = os.Stat(pluginPath)
		Expect(err).NotTo(HaveOccurred(), "plugin binary not found at %s", pluginPath)
	})
})
