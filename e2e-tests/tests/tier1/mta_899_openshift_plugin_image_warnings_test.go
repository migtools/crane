package e2e

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/konveyor/crane/e2e-tests/config"
	. "github.com/konveyor/crane/e2e-tests/framework"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Image resource warnings for content crane does not migrate", func() {
	It("[MTA-899] warns when an exported app contains an OCP image reference (crane#681)", Label("tier1"), func() {
		if runtime.GOOS == "windows" {
			Skip("Windows E2E runner not yet available — tracked in migtools/crane#1196")
		}
		appName := "app-with-empty-pvc"
		namespace := "image-resource-warnings"
		scenario := NewMigrationScenario(
			appName,
			namespace,
			config.K8sDeployBin,
			config.CraneBin,
			config.SourceContext,
			config.TargetContext,
		)
		srcApp := scenario.SrcApp

		By("Deploy a simple app on the source cluster")
		Expect(PrepareSourceAppNoQuiesce(srcApp)).NotTo(HaveOccurred())

		paths, err := NewScenarioPaths("crane-image-warning-*")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			By("Cleanup source app and temp dir")
			if err := srcApp.Cleanup(); err != nil {
				log.Printf("cleanup: failed to remove app: %v", err)
			}
			if paths.TempDir != "" {
				if err := os.RemoveAll(paths.TempDir); err != nil {
					log.Printf("cleanup: failed to remove temp dir %q: %v", paths.TempDir, err)
				}
			}
		})

		By("Run crane export")
		exportOut, err := exec.Command(config.CraneBin, "export",
			"--context", srcApp.Context,
			"--namespace", srcApp.Namespace,
			"--export-dir", paths.ExportDir,
		).CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "crane export failed: %s", string(exportOut))

		By("Simulate the app containing an OCP image reference (ImageStream)")
		imageStreamYAML := fmt.Sprintf(`
apiVersion: image.openshift.io/v1
kind: ImageStream
metadata:
  name: demo-app
  namespace: %s
spec:
  lookupPolicy:
    local: false
`, namespace)
		resourceDir := filepath.Join(paths.ExportDir, "resources", namespace)
		Expect(os.WriteFile(
			filepath.Join(resourceDir, "ImageStream_image.openshift.io_v1_demo-app.yaml"),
			[]byte(imageStreamYAML), 0o644,
		)).NotTo(HaveOccurred())

		// Detect if plugin-manager is available (upstream) or plugin is bundled (downstream)
		pluginDir := filepath.Join(paths.TempDir, "plugins")
		helpOut, _ := exec.Command(config.CraneBin, "--help").CombinedOutput()
		hasPluginManager := false
		if len(helpOut) > 0 {
			hasPluginManager = exec.Command(config.CraneBin, "plugin-manager", "--help").Run() == nil
		}

		if hasPluginManager {
			By("Install OpenShiftPlugin into an isolated plugin dir")
			Expect(os.MkdirAll(pluginDir, 0o755)).NotTo(HaveOccurred())
			installOut, err := exec.Command(config.CraneBin, "plugin-manager", "add", "OpenShiftPlugin", "--plugin-dir", pluginDir).CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "failed to install OpenShiftPlugin: %s", string(installOut))
		} else {
			By("Using bundled OpenShiftPlugin")
			// Plugin is packaged with the binary, verify it's available
			listOut, _ := exec.Command(config.CraneBin, "transform", "list-plugins").CombinedOutput()
			Expect(string(listOut)).To(ContainSubstring("OpenShiftPlugin"),
				"expected OpenShiftPlugin to be bundled, but it's not listed:\n%s", string(listOut))
		}

		By("Run crane transform and verify it warns about the ImageStream")
		transformCmd := exec.Command(config.CraneBin, "transform",
			"--export-dir", paths.ExportDir,
			"--transform-dir", paths.TransformDir,
		)
		if hasPluginManager {
			// Upstream: use the isolated plugin directory
			transformCmd.Args = append(transformCmd.Args, "--plugin-dir", pluginDir)
		}
		// Downstream: no --plugin-dir needed, uses bundled plugin location
		transformOut, _ := transformCmd.CombinedOutput()

		output := string(transformOut)
		Expect(output).To(ContainSubstring(fmt.Sprintf("ImageStream '%s/demo-app' detected", namespace)),
			"expected OpenShiftPlugin to warn about the ImageStream it does not migrate:\n%s", output)
		Expect(output).To(ContainSubstring("images from internal registry are NOT migrated automatically"))
	})
})
