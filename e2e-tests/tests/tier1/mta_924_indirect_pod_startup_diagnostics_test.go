package e2e

import (
	"fmt"
	"log"
	"strings"

	"github.com/konveyor/crane/e2e-tests/config"
	. "github.com/konveyor/crane/e2e-tests/framework"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// bogusDestStorageClass is a storage class name that does not exist on any
// cluster. Pointing --dest-storage-class at it makes crane create a destination
// PVC that can never bind: the provisioner emits a ProvisioningFailed event
// ("storageclass.storage.k8s.io ... not found"), the download mover pod stays
// Pending, and crane's pod-start wait returns early with startup diagnostics
// (issue #997, PR #1156) instead of only naming the pod. The name is test-scoped
// so it cannot collide with a real class.
const bogusDestStorageClass = "mta-924-nonexistent-storage-class"

var _ = Describe("Indirect transfer reports mover pod startup diagnostics when the destination PVC cannot be provisioned", func() {
	It("[MTA-924] Should report pod startup diagnostics and a storage-class remediation hint when --dest-storage-class does not exist",
		Label("tier1", "pvc-transfer", "indirect"), func() {

			if config.CloudStorage == "" || config.RcloneConfigFile == "" {
				Skip("indirect transfer not configured: requires --cloud-storage and --rclone-config-file")
			}

			namespace := "indirect-pod-diagnostics-k8s"
			app := deployIndirectApp(namespace, "crane-indirect-pod-diagnostics-*")

			By("Confirm the bogus destination storage class really does not exist on the target cluster")
			// Precondition: if a class by this name somehow existed, the destination
			// PVC would bind and the diagnostics path would never run, silently
			// invalidating the test. Assert it is truly absent first.
			//
			// Use the privileged scenario runner, not app.kubectlTgt: StorageClass is
			// cluster-scoped, and in non-admin mode app.kubectlTgt is only a
			// namespace-scoped runner that cannot read cluster-scoped resources (the
			// "get storageclass" would be forbidden). The transfer path below keeps
			// using the non-admin runner so the admin-mode behavior under test is
			// unchanged.
			scOut, err := app.scenario.KubectlTgt.Run(
				"get", "storageclass", bogusDestStorageClass, "--ignore-not-found=true", "-o", "name")
			Expect(err).NotTo(HaveOccurred(),
				"precondition: failed to query storage class %q on target", bogusDestStorageClass)
			Expect(strings.TrimSpace(scOut)).To(BeEmpty(),
				"precondition: storage class %q must not exist on the target cluster", bogusDestStorageClass)

			By("Run indirect transfer-pvc with a nonexistent --dest-storage-class")
			// The source upload succeeds (the PVC holds the seeded data), then crane
			// creates the destination PVC with the bogus class and waits for the
			// download mover pod to start. The PVC never binds, so crane returns
			// early from the pod-start wait with the new diagnostics attached.
			runner := app.scenario.CraneNonAdmin
			runner.WorkDir = app.workDir
			output, transferErr := runner.TransferPVCWithOutput(TransferPVCOptions{
				SourceContext:    app.srcApp.Context,
				TargetContext:    app.tgtApp.Context,
				PVCName:          app.pvcName,
				PVCNamespaceMap:  fmt.Sprintf("%s:%s", app.srcApp.Namespace, app.tgtApp.Namespace),
				DestStorageClass: bogusDestStorageClass,
				CloudStorage:     config.CloudStorage,
				RcloneConfigFile: config.RcloneConfigFile,
			})

			By("Verify transfer-pvc failed")
			Expect(transferErr).To(HaveOccurred(),
				"transfer-pvc should fail when the destination PVC's storage class does not exist")
			log.Printf("transfer-pvc returned expected error; output:\n%s", output)

			By("Verify the failure is attributed to the download mover pod not starting")
			Expect(output).To(ContainSubstring("download pod failed"),
				"the failure should come from the download mover pod wait, not an earlier phase")
			Expect(output).To(ContainSubstring("provisioning failed"),
				"the error should name the destination PVC provisioning failure that blocked the pod")

			By("Verify the new startup diagnostics block is present (issue #997)")
			Expect(output).To(ContainSubstring("diagnostics:"),
				"the error should include the startup diagnostics block added in PR #1156")

			By("Verify diagnostics report the destination PVC binding status and requested storage class")
			// e.g. "PVC <name>: phase=Pending storageClass=\"mta-924-nonexistent-storage-class\""
			Expect(output).To(ContainSubstring(fmt.Sprintf("PVC %s:", app.pvcName)),
				"diagnostics should report the destination PVC by name")
			Expect(output).To(ContainSubstring("phase=Pending"),
				"diagnostics should show the destination PVC is still Pending (unbound)")
			Expect(output).To(ContainSubstring("storageClass="+fmt.Sprintf("%q", bogusDestStorageClass)),
				"diagnostics should show the missing storage class the PVC requested")

			By("Verify diagnostics surface the ProvisioningFailed warning event")
			Expect(output).To(ContainSubstring("warning events:"),
				"diagnostics should include recent Warning events for the PVC")
			Expect(output).To(ContainSubstring("ProvisioningFailed"),
				"diagnostics should surface the ProvisioningFailed event from the provisioner")

			By("Verify the storage-class remediation hint is emitted")
			// The hint wording depends on the identity crane runs as. CraneNonAdmin
			// uses the non-admin context by default but the cluster-admin context when
			// --run-as=admin (see NewMigrationScenario), so gate the identity-specific
			// wording on config.RunAs. Either way a hint must appear and point at
			// --dest-storage-class.
			Expect(output).To(ContainSubstring("hint:"),
				"diagnostics should include a remediation hint")
			Expect(output).To(ContainSubstring("--dest-storage-class"),
				"for a full indirect transfer the hint should still point at --dest-storage-class")

			if config.RunAs == "admin" {
				By("Verify the hint asserts the class is missing (an admin caller can list storage classes)")
				// With admin credentials crane lists StorageClasses and confirms the
				// bogus class is absent, so it asserts absence instead of hedging.
				Expect(output).To(ContainSubstring("which does not exist"),
					"an admin caller can confirm the class is missing, so the hint should assert absence")
				Expect(output).NotTo(ContainSubstring("which may not exist"),
					"an admin caller should not emit the hedged non-admin wording")
			} else {
				By("Verify the hint hedges because a non-admin caller can't list storage classes (PR #1178)")
				// A namespace-admin can't list cluster-scoped StorageClasses, so crane
				// can't confirm the class is missing: it hedges and gates remediation on
				// the user confirming first. This fallback lands with PR #1178, which
				// this branch is meant to merge on top of, so these assertions pass only
				// once #1178 is in the branch.
				Expect(output).To(ContainSubstring("which may not exist"),
					"a non-admin caller can't confirm the class is missing, so the hint must hedge, not assert absence")
				Expect(output).To(ContainSubstring("couldn't list storage classes to confirm"),
					"the hint should explain why the class couldn't be verified (no permission to list storage classes)")
				Expect(output).To(ContainSubstring("only if it is missing"),
					"the hint must gate destructive remediation on the user first confirming the class is missing")
			}

			By("Wait for the ephemeral indirect-transfer pods to be cleaned up after the failure")
			// crane's deferred cleanup runs on failure too, so the mover pods it
			// created should not be left behind just because the transfer errored.
			Eventually(func() (string, error) {
				return app.kubectlSrc.Run("get", "pods", "-n", app.srcApp.Namespace, "-o", "name")
			}, "120s", "3s").ShouldNot(ContainSubstring("rclone"))
			Eventually(func() (string, error) {
				return app.kubectlTgt.Run("get", "pods", "-n", app.tgtApp.Namespace, "-o", "name")
			}, "120s", "3s").ShouldNot(ContainSubstring("rclone"))
		})
})
