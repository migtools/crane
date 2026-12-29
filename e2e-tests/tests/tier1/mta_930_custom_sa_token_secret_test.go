package e2e

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/konveyor/crane/e2e-tests/config"
	. "github.com/konveyor/crane/e2e-tests/framework"
	"github.com/konveyor/crane/e2e-tests/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Migrate custom SA token secret", func() {
	// crane-lib KubernetesPlugin whitelists any Secret of type
	// kubernetes.io/service-account-token that carries the
	// kubernetes.io/service-account.name annotation, regardless of the SA name.
	// This test documents that behaviour: the token secret is stripped from the
	// output, while the owning ServiceAccount is preserved.
	It("[MTA-930] custom SA token secret is stripped by crane (not migrated to target)", Label("tier1"), func() {
		namespace := "crane-custom-sa-token-test"

		scenario := NewMigrationScenario(
			namespace,
			namespace,
			config.K8sDeployBin,
			config.CraneBin,
			config.SourceContext,
			config.TargetContext,
		)
		kubectlSrc := scenario.KubectlSrc
		kubectlTgt := scenario.KubectlTgt

		paths, err := NewScenarioPaths("crane-export-*")
		Expect(err).NotTo(HaveOccurred())
		exportOpts := ExportOptions{Namespace: namespace, ExportDir: paths.ExportDir}
		transformOpts := TransformOptions{ExportDir: paths.ExportDir, TransformDir: paths.TransformDir}
		applyOpts := ApplyOptions{TransformDir: paths.TransformDir, OutputDir: paths.OutputDir}

		// Cleanup is registered before any cluster operations so it runs even if
		// namespace creation or setup fails mid-way.
		DeferCleanup(func() {
			By("Cleanup temp directory")
			if paths.TempDir != "" {
				log.Printf("Removing temp dir: %s\n", paths.TempDir)
				if err := os.RemoveAll(paths.TempDir); err != nil {
					log.Printf("cleanup: failed to remove temp dir %q: %v", paths.TempDir, err)
				}
			}
			By("Cleanup source namespace")
			if _, err := kubectlSrc.Run("delete", "namespace", namespace, "--ignore-not-found=true"); err != nil {
				log.Printf("cleanup: failed to delete source namespace: %v", err)
			}
			By("Cleanup target namespace")
			if _, err := kubectlTgt.Run("delete", "namespace", namespace, "--ignore-not-found=true"); err != nil {
				log.Printf("cleanup: failed to delete target namespace: %v", err)
			}
		})

		By("Create namespace on source")
		Expect(kubectlSrc.CreateNamespace(namespace)).NotTo(HaveOccurred())

		By("Create custom ServiceAccount on source")
		_, err = kubectlSrc.Run("create", "serviceaccount", "app-sa", "-n", namespace)
		Expect(err).NotTo(HaveOccurred())

		By("Create custom SA token secret on source")
		secretYAML := strings.ReplaceAll(`apiVersion: v1
kind: Secret
type: kubernetes.io/service-account-token
metadata:
  name: app-sa-token
  namespace: __NAMESPACE__
  annotations:
    kubernetes.io/service-account.name: app-sa
`, "__NAMESPACE__", namespace)
		secretYAMLPath := filepath.Join(paths.TempDir, "app-sa-token.yaml")
		Expect(os.WriteFile(secretYAMLPath, []byte(secretYAML), 0600)).NotTo(HaveOccurred())
		_, err = kubectlSrc.Run("apply", "-f", secretYAMLPath)
		Expect(err).NotTo(HaveOccurred())

		By("Wait for token controller to populate the secret")
		Eventually(func() (map[string]string, error) {
			return GetSecretData(kubectlSrc, namespace, "app-sa-token")
		}, "5m", "2s").ShouldNot(BeEmpty())

		// Use admin runner: this test checks transform behaviour, not RBAC;
		// CraneNonAdmin produces Forbidden failures for cluster-scoped resource
		// discovery that would pollute the export failures directory.
		runner := scenario.Crane
		runner.WorkDir = paths.TempDir

		By("Run crane export/transform/apply pipeline")
		log.Printf("Running crane pipeline for namespace %s\n", namespace)
		Expect(RunCranePipelineWithChecks(runner, exportOpts, transformOpts, applyOpts)).NotTo(HaveOccurred())
		log.Printf("Crane pipeline completed for namespace %s\n", namespace)

		By("Verify no export failures")
		failuresDir := filepath.Join(paths.ExportDir, "failures", namespace)
		hasFiles, _, err := utils.HasFilesRecursively(failuresDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(hasFiles).To(BeFalse(), "unexpected files in export failures directory")

		By("Verify custom SA token secret was exported (present in export directory)")
		exportedSecret := filepath.Join(paths.ExportDir, "resources", namespace, "Secret__v1_"+namespace+"_app-sa-token.yaml")
		exportedMatches, err := filepath.Glob(exportedSecret)
		Expect(err).NotTo(HaveOccurred())
		Expect(exportedMatches).NotTo(BeEmpty(), "expected secret to be discovered and exported before transform")

		By("Verify custom SA token secret is NOT in output directory (stripped by crane)")
		outputSecret := filepath.Join(paths.OutputDir, "resources", namespace, "Secret__v1_"+namespace+"_app-sa-token.yaml")
		secretMatches, err := filepath.Glob(outputSecret)
		Expect(err).NotTo(HaveOccurred())
		Expect(secretMatches).To(BeEmpty(), "custom SA token secret should be stripped by the KubernetesPlugin transform")

		By("Verify ServiceAccount is present in output directory (not stripped)")
		outputSA := filepath.Join(paths.OutputDir, "resources", namespace, "ServiceAccount__v1_"+namespace+"_app-sa.yaml")
		saMatches, err := filepath.Glob(outputSA)
		Expect(err).NotTo(HaveOccurred())
		Expect(saMatches).NotTo(BeEmpty(), "expected ServiceAccount manifest in output directory")

		By("Dry-run apply output manifests on target")
		Expect(kubectlTgt.CreateNamespace(namespace)).NotTo(HaveOccurred())
		Expect(kubectlTgt.ValidateApplyDir(paths.OutputDir)).NotTo(HaveOccurred())

		By("Apply rendered manifests to target")
		log.Printf("Applying rendered manifests on target namespace %s from %s\n", namespace, paths.OutputDir)
		Expect(ApplyOutputToTarget(kubectlTgt, namespace, paths.OutputDir)).NotTo(HaveOccurred())

		By("Verify ServiceAccount is present on target")
		_, err = kubectlTgt.Run("get", "serviceaccount", "app-sa", "-n", namespace)
		Expect(err).NotTo(HaveOccurred())

		By("Verify custom SA token secret is not present on target (was not migrated)")
		out, err := kubectlTgt.Run("get", "secret", "app-sa-token", "-n", namespace, "--ignore-not-found=true")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).NotTo(ContainSubstring("app-sa-token"), "app-sa-token secret should not exist on target")
	})
})
