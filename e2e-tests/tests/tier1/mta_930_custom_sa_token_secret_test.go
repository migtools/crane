package e2e

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/konveyor/crane/e2e-tests/config"
	. "github.com/konveyor/crane/e2e-tests/framework"
	"github.com/konveyor/crane/e2e-tests/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Migrate custom SA token secret", func() {
	It("[MTA-930] custom SA token secret migrates as-is with correct type", Label("tier1"), func() {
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
		secretYAML := fmt.Sprintf(`apiVersion: v1
kind: Secret
type: kubernetes.io/service-account-token
metadata:
  name: app-sa-token
  namespace: %s
  annotations:
    kubernetes.io/service-account.name: app-sa
`, namespace)
		secretYAMLPath := filepath.Join(paths.TempDir, "app-sa-token.yaml")
		Expect(os.WriteFile(secretYAMLPath, []byte(secretYAML), 0600)).NotTo(HaveOccurred())
		_, err = kubectlSrc.Run("apply", "-f", secretYAMLPath)
		Expect(err).NotTo(HaveOccurred())

		By("Wait for token controller to populate the secret")
		Eventually(func() (map[string]string, error) {
			return GetSecretData(kubectlSrc, namespace, "app-sa-token")
		}, "30s", "2s").ShouldNot(BeEmpty())

		By("Capture source SA token secret data")
		srcData, err := GetSecretData(kubectlSrc, namespace, "app-sa-token")
		Expect(err).NotTo(HaveOccurred())
		Expect(srcData["token"]).NotTo(BeEmpty())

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

		By("Verify custom SA token secret is present in output directory (not stripped by crane)")
		_ = filepath.Walk(filepath.Join(paths.OutputDir, "resources", namespace), func(p string, _ os.FileInfo, err error) error {
			if err == nil {
				log.Printf("output file: %s\n", p)
			}
			return nil
		})
		matches, err := filepath.Glob(filepath.Join(paths.OutputDir, "resources", namespace, "Secret__*_app-sa-token.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(matches).NotTo(BeEmpty(), "expected manifest for custom SA token secret in output directory")

		By("Verify output manifest contains stale token data from source (crane migrates as-is)")
		manifestContent, err := os.ReadFile(matches[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(string(manifestContent)).To(ContainSubstring(srcData["token"]))

		By("Dry-run apply output manifests on target")
		Expect(kubectlTgt.CreateNamespace(namespace)).NotTo(HaveOccurred())
		Expect(kubectlTgt.ValidateApplyDir(paths.OutputDir)).NotTo(HaveOccurred())

		By("Apply rendered manifests to target")
		log.Printf("Applying rendered manifests on target namespace %s from %s\n", namespace, paths.OutputDir)
		Expect(ApplyOutputToTarget(kubectlTgt, namespace, paths.OutputDir)).NotTo(HaveOccurred())

		By("Verify custom SA token secret is present on target with correct type and data")
		Eventually(func() error {
			return VerifySecret(kubectlTgt, namespace, "app-sa-token", "kubernetes.io/service-account-token", map[string]string{})
		}, "30s", "2s").Should(Succeed())
	})
})
