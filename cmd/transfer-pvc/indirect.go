package transfer_pvc

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"sort"

	"strings"
	"time"

	crlog "github.com/konveyor/crane/internal/log"
	"github.com/sirupsen/logrus"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/konveyor/crane-lib/state_transfer/transfer/indirect"
)

// podStartTimeout bounds how long followPodLogsUntilComplete waits for a mover
// pod to reach Running before giving up and reporting startup diagnostics. It is
// a package variable (not a literal) so tests can shorten it; production code
// never reassigns it.
var podStartTimeout = 5 * time.Minute

func (t *TransferPVCCommand) runIndirect() error {
	crlog.InitControllerRuntimeLogger("transfer-pvc")
	log := t.log
	log.Infof("Starting indirect PVC transfer: %s/%s -> %s/%s", t.PVC.Namespace.source, t.PVC.Name.source, t.PVC.Namespace.destination, t.PVC.Name.destination)

	t.printIndirectBanner()

	if t.UploadOnly {
		return t.runIndirectUploadOnly()
	}
	if t.DownloadOnly {
		return t.runIndirectDownloadOnly()
	}
	return t.runIndirectFull()
}

func (t *TransferPVCCommand) printIndirectBanner() {
	fmt.Fprintf(os.Stderr, "\ncrane transfer-pvc (indirect via cloud storage)\n")
	fmt.Fprintf(os.Stderr, "source context:      %s\n", t.SourceContext)
	fmt.Fprintf(os.Stderr, "destination context: %s\n", t.DestinationContext)
	fmt.Fprintf(os.Stderr, "PVC:                 %s/%s -> %s/%s\n",
		t.PVC.Namespace.source, t.PVC.Name.source,
		t.PVC.Namespace.destination, t.PVC.Name.destination)
	fmt.Fprintf(os.Stderr, "cloud storage:       %s\n", t.CloudStorage)
	fmt.Fprintln(os.Stderr)
}

func (t *TransferPVCCommand) getSourceClients() (client.Client, *rest.Config, error) {
	srcClient, err := t.getClientFromContext(t.SourceContext)
	if err != nil {
		t.log.Debugf("Unable to get source client: %v", err)
		return nil, nil, fmt.Errorf("unable to get source client: %w", err)
	}
	srcCfg, err := t.getRestConfigFromContext(t.SourceContext)
	if err != nil {
		t.log.Debugf("Unable to get source rest config: %v", err)
		return nil, nil, fmt.Errorf("unable to get source rest config: %w", err)
	}
	return srcClient, srcCfg, nil
}

func (t *TransferPVCCommand) getDestClients() (client.Client, *rest.Config, error) {
	destClient, err := t.getClientFromContext(t.DestinationContext)
	if err != nil {
		t.log.Debugf("Unable to get destination client: %v", err)
		return nil, nil, fmt.Errorf("unable to get destination client: %w", err)
	}
	destCfg, err := t.getRestConfigFromContext(t.DestinationContext)
	if err != nil {
		t.log.Debugf("Unable to get destination rest config: %v", err)
		return nil, nil, fmt.Errorf("unable to get destination rest config: %w", err)
	}
	return destClient, destCfg, nil
}

func (t *TransferPVCCommand) readSourcePVC(srcClient client.Client) (*corev1.PersistentVolumeClaim, error) {
	fmt.Fprintln(os.Stderr, "[1/4] Reading source PVC ...")
	srcPVC := &corev1.PersistentVolumeClaim{}
	err := srcClient.Get(context.TODO(), client.ObjectKey{
		Namespace: t.PVC.Namespace.source,
		Name:      t.PVC.Name.source,
	}, srcPVC)
	if err != nil {
		t.log.Debugf("Unable to get source PVC %s/%s: %v", t.PVC.Namespace.source, t.PVC.Name.source, err)
		return nil, fmt.Errorf("unable to get source PVC: %w", err)
	}
	fmt.Fprintln(os.Stderr, "[1/4] Reading source PVC ... ok")
	return srcPVC, nil
}

func (t *TransferPVCCommand) readRcloneConfigData() ([]byte, error) {
	configData, err := t.readRcloneConfigFile()
	if err != nil {
		t.log.Debugf("Failed to read rclone config file: %v", err)
		return nil, err
	}
	if configData == nil {
		return nil, nil
	}
	if t.Encrypt {
		if hasRcloneSection(configData, "encrypted") {
			t.log.Debugf("Rclone config already contains an [encrypted] section")
			return nil, fmt.Errorf("rclone config already contains an [encrypted] section; remove it or omit --encrypt")
		}
		remotePath := fmt.Sprintf("%s/%s/%s", t.CloudStorage, t.PVC.Namespace.source, t.PVC.Name.source)
		cryptSection, err := generateCryptSection(remotePath, t.log)
		if err != nil {
			return nil, fmt.Errorf("failed to generate encryption config: %w", err)
		}
		configData = append(configData, '\n')
		configData = append(configData, []byte(cryptSection)...)
	}
	return configData, nil
}

// setupRcloneSecret creates a temporary rclone Secret on the given cluster when
// configData is non-nil, returning the secret name and a cleanup function. When
// configData is nil (no --rclone-config-file), it falls back to the pre-existing
// --rclone-config-secret value with a no-op cleanup. The secret is validated on
// the given cluster before returning; if validation fails after creation, the
// temporary secret is deleted before the error is returned.
func (t *TransferPVCCommand) setupRcloneSecret(
	c client.Client,
	namespace, pvcName, side string,
	configData []byte,
) (string, func(), error) {
	if configData == nil {
		secretName := t.RcloneConfigSecret
		if secretName == "" {
			return "", func() {}, nil
		}
		if err := t.validateRcloneConfigSecretOnCluster(secretName, c, namespace, side); err != nil {
			return "", nil, err
		}
		return secretName, func() {}, nil
	}

	secretName, err := t.createTempRcloneSecretFromData(c, namespace, configData, pvcName)
	if err != nil {
		return "", nil, fmt.Errorf("failed to create rclone config secret on %s: %w", side, err)
	}

	cleanup := func() {
		t.deleteTempRcloneSecret(c, secretName, namespace, side)
	}

	if err := t.validateRcloneConfigSecretOnCluster(secretName, c, namespace, side); err != nil {
		cleanup()
		return "", nil, err
	}

	return secretName, cleanup, nil
}

func (t *TransferPVCCommand) runIndirectUploadOnly() error {
	log := t.log

	srcClient, srcCfg, err := t.getSourceClients()
	if err != nil {
		return err
	}

	srcPVC, err := t.readSourcePVC(srcClient)
	if err != nil {
		return err
	}

	configData, err := t.readRcloneConfigData()
	if err != nil {
		return err
	}
	configSecret, cleanupSecret, err := t.setupRcloneSecret(srcClient, t.PVC.Namespace.source, t.PVC.Name.source, "source", configData)
	if err != nil {
		return err
	}
	defer cleanupSecret()

	uploadSecCtx, err := getSourcePodSecurityContext(srcClient, srcPVC.Namespace, srcPVC.Name, t.SourceImage)
	if err != nil {
		log.Warnf("Could not determine source security context: %v", err)
		uploadSecCtx = &corev1.PodSecurityContext{}
	}

	transfer := indirect.New(srcClient, nil, indirect.Options{
		Image:                 t.SourceImage,
		CloudStorage:          t.CloudStorage,
		ConfigSecret:          configSecret,
		Encrypt:               t.Encrypt,
		KeepCloudData:         t.KeepCloudData,
		UploadSecurityContext: *uploadSecCtx,
	})

	defer func() {
		fmt.Fprintln(os.Stderr, "[4/4] Cleaning up transfer pods ...")
		if err := transfer.Cleanup(context.TODO(), srcClient, srcPVC.Namespace, srcPVC.Name); err != nil {
			log.Warnf("Source cleanup warning: %v", err)
		}
		fmt.Fprintln(os.Stderr, "[4/4] Cleaning up transfer pods ... ok")
	}()

	fmt.Fprintln(os.Stderr, "[2/4] Uploading data to cloud storage ...")
	uploadPod, err := transfer.Upload(context.TODO(), srcPVC)
	if err != nil {
		log.Debugf("Upload failed: %v", err)
		return fmt.Errorf("upload failed: %w", err)
	}
	if err := followPodLogsUntilComplete(srcCfg, srcClient, uploadPod.Name, uploadPod.Namespace, "rclone", log, nil, false); err != nil {
		return fmt.Errorf("upload pod failed: %w", err)
	}
	fmt.Fprintln(os.Stderr, "[2/4] Uploading data to cloud storage ... ok")

	t.cleanupCloudStorage(os.Stderr, "[3/4]",
		func() (*corev1.Pod, error) {
			return transfer.CleanupCloudData(context.TODO(), srcClient, srcPVC.Namespace, srcPVC.Name, srcPVC.Namespace, srcPVC.Name)
		},
		func(pod *corev1.Pod) error {
			return followPodLogsUntilComplete(srcCfg, srcClient, pod.Name, pod.Namespace, "rclone", log, nil, false)
		},
	)

	fmt.Fprintln(os.Stderr, "\nSummary\n-------")
	fmt.Fprintln(os.Stderr, "PVC data upload: succeeded")
	fmt.Fprintf(os.Stderr, "Transfer ID:       %s/%s\n", srcPVC.Namespace, srcPVC.Name)
	if t.KeepCloudData {
		fmt.Fprintf(os.Stderr, "Cloud data path:   %s/%s/%s\n", t.CloudStorage, srcPVC.Namespace, srcPVC.Name)
	} else {
		fmt.Fprintln(os.Stderr, "Cloud data:        cleaned up (use --keep-cloud-data for a later download)")
	}
	return nil
}

func (t *TransferPVCCommand) runIndirectDownloadOnly() error {
	log := t.log

	destClient, destCfg, err := t.getDestClients()
	if err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "[1/4] Reading destination PVC ...")
	destPVC, err := t.existingDownloadPVC(context.TODO(), destClient)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "[1/4] Reading destination PVC ... ok")

	configData, err := t.readRcloneConfigData()
	if err != nil {
		return err
	}
	configSecret, cleanupSecret, err := t.setupRcloneSecret(destClient, t.PVC.Namespace.destination, t.PVC.Name.destination, "destination", configData)
	if err != nil {
		return err
	}
	defer cleanupSecret()

	downloadSecCtx, err := getTargetPodSecurityContext(destClient, destPVC.Namespace, destPVC.Name, t.SourceImage)
	if err != nil {
		log.Warnf("Could not determine target security context: %v", err)
		downloadSecCtx = &corev1.PodSecurityContext{}
	}

	transfer := indirect.New(nil, destClient, indirect.Options{
		Image:                   t.SourceImage,
		CloudStorage:            t.CloudStorage,
		ConfigSecret:            configSecret,
		Encrypt:                 t.Encrypt,
		KeepCloudData:           t.KeepCloudData,
		DownloadSecurityContext: *downloadSecCtx,
	})

	defer func() {
		fmt.Fprintln(os.Stderr, "[4/4] Cleaning up transfer pods ...")
		if err := transfer.Cleanup(context.TODO(), destClient, destPVC.Namespace, destPVC.Name); err != nil {
			log.Warnf("Destination cleanup warning: %v", err)
		}
		fmt.Fprintln(os.Stderr, "[4/4] Cleaning up transfer pods ... ok")
	}()

	fmt.Fprintln(os.Stderr, "[2/4] Downloading data from cloud storage ...")
	downloadPod, err := transfer.Download(context.TODO(), destPVC, t.PVC.Namespace.source, t.PVC.Name.source)
	if err != nil {
		return fmt.Errorf("download failed: %w", err)
	}
	if err := followPodLogsUntilComplete(destCfg, destClient, downloadPod.Name, downloadPod.Namespace, "rclone", log, destPVC, true); err != nil {
		return fmt.Errorf("download pod failed: %w", err)
	}
	fmt.Fprintln(os.Stderr, "[2/4] Downloading data from cloud storage ... ok")

	t.cleanupCloudStorage(os.Stderr, "[3/4]",
		func() (*corev1.Pod, error) {
			return transfer.CleanupCloudData(context.TODO(), destClient, destPVC.Namespace, destPVC.Name, t.PVC.Namespace.source, t.PVC.Name.source)
		},
		func(pod *corev1.Pod) error {
			return followPodLogsUntilComplete(destCfg, destClient, pod.Name, pod.Namespace, "rclone", log, nil, true)
		},
	)

	fmt.Fprintln(os.Stderr, "\nSummary\n-------")
	fmt.Fprintln(os.Stderr, "PVC data download: succeeded")
	fmt.Fprintf(os.Stderr, "Cloud data path:     %s/%s/%s\n", t.CloudStorage, t.PVC.Namespace.source, t.PVC.Name.source)
	return nil
}

func (t *TransferPVCCommand) runIndirectFull() error {
	log := t.log

	srcClient, srcCfg, err := t.getSourceClients()
	if err != nil {
		return err
	}
	destClient, destCfg, err := t.getDestClients()
	if err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "[1/6] Reading source PVC ...")
	srcPVC := &corev1.PersistentVolumeClaim{}
	err = srcClient.Get(context.TODO(), client.ObjectKey{
		Namespace: t.PVC.Namespace.source,
		Name:      t.PVC.Name.source,
	}, srcPVC)
	if err != nil {
		log.Debugf("Unable to get source PVC %s/%s: %v", t.PVC.Namespace.source, t.PVC.Name.source, err)
		return fmt.Errorf("unable to get source PVC: %w", err)
	}
	fmt.Fprintln(os.Stderr, "[1/6] Reading source PVC ... ok")

	configData, err := t.readRcloneConfigData()
	if err != nil {
		return err
	}
	// Both clusters receive the same config data; the source secret name is used
	// as the configSecret for the transfer.
	configSecret, cleanupSourceSecret, err := t.setupRcloneSecret(srcClient, t.PVC.Namespace.source, t.PVC.Name.source, "source", configData)
	if err != nil {
		return err
	}
	defer cleanupSourceSecret()

	_, cleanupDestSecret, err := t.setupRcloneSecret(destClient, t.PVC.Namespace.destination, t.PVC.Name.destination, "destination", configData)
	if err != nil {
		return err
	}
	defer cleanupDestSecret()

	// Create destination PVC
	fmt.Fprintln(os.Stderr, "[2/6] Creating destination PVC ...")
	destPVC := t.buildDestinationPVC(srcPVC)
	err = t.createDestinationPVC(context.TODO(), destClient, destPVC)
	if err != nil {
		log.Debugf("Unable to create destination PVC %s/%s: %v", destPVC.Namespace, destPVC.Name, err)
		return fmt.Errorf("unable to create destination PVC: %w", err)
	}
	fmt.Fprintln(os.Stderr, "[2/6] Creating destination PVC ... ok")

	// Get security contexts for source and target separately
	uploadSecCtx, err := getSourcePodSecurityContext(srcClient, srcPVC.Namespace, srcPVC.Name, t.SourceImage)
	if err != nil {
		log.Warnf("Could not determine source security context: %v", err)
		uploadSecCtx = &corev1.PodSecurityContext{}
	}

	// Indirect transfer uses a single Image (SourceImage) for upload and download.
	downloadSecCtx, err := getTargetPodSecurityContext(destClient, destPVC.Namespace, destPVC.Name, t.SourceImage)
	if err != nil {
		log.Warnf("Could not determine target security context: %v", err)
		downloadSecCtx = &corev1.PodSecurityContext{}
	}
	if downloadSecCtx.RunAsUser == nil && uploadSecCtx.RunAsUser != nil {
		downloadSecCtx = uploadSecCtx
	}

	transfer := indirect.New(srcClient, destClient, indirect.Options{
		Image:                   t.SourceImage,
		CloudStorage:            t.CloudStorage,
		ConfigSecret:            configSecret,
		Encrypt:                 t.Encrypt,
		KeepCloudData:           t.KeepCloudData,
		UploadSecurityContext:   *uploadSecCtx,
		DownloadSecurityContext: *downloadSecCtx,
	})

	defer func() {
		fmt.Fprintln(os.Stderr, "[6/6] Cleaning up transfer pods ...")
		if err := transfer.Cleanup(context.TODO(), srcClient, srcPVC.Namespace, srcPVC.Name); err != nil {
			log.Warnf("Source cleanup warning: %v", err)
		}
		if err := transfer.Cleanup(context.TODO(), destClient, destPVC.Namespace, destPVC.Name); err != nil {
			log.Warnf("Destination cleanup warning: %v", err)
		}
		fmt.Fprintln(os.Stderr, "[6/6] Cleaning up transfer pods ... ok")
	}()

	fmt.Fprintln(os.Stderr, "[3/6] Uploading data to cloud storage ...")
	uploadPod, err := transfer.Upload(context.TODO(), srcPVC)
	if err != nil {
		log.Debugf("Upload failed: %v", err)
		return fmt.Errorf("upload failed: %w", err)
	}
	if err := followPodLogsUntilComplete(srcCfg, srcClient, uploadPod.Name, uploadPod.Namespace, "rclone", log, nil, false); err != nil {
		return fmt.Errorf("upload pod failed: %w", err)
	}
	fmt.Fprintln(os.Stderr, "[3/6] Uploading data to cloud storage ... ok")

	fmt.Fprintln(os.Stderr, "[4/6] Downloading data from cloud storage ...")
	downloadPod, err := transfer.Download(context.TODO(), destPVC, srcPVC.Namespace, srcPVC.Name)
	if err != nil {
		log.Debugf("Download failed: %v", err)
		return fmt.Errorf("download failed: %w", err)
	}
	if err := followPodLogsUntilComplete(destCfg, destClient, downloadPod.Name, downloadPod.Namespace, "rclone", log, destPVC, false); err != nil {
		return fmt.Errorf("download pod failed: %w", err)
	}
	fmt.Fprintln(os.Stderr, "[4/6] Downloading data from cloud storage ... ok")

	// Cleanup cloud data. Failures here are non-fatal (the data transfer has
	// already succeeded), so this never aborts the transfer.
	t.cleanupCloudStorage(os.Stderr, "[5/6]",
		func() (*corev1.Pod, error) {
			return transfer.CleanupCloudData(context.TODO(), srcClient, srcPVC.Namespace, srcPVC.Name, srcPVC.Namespace, srcPVC.Name)
		},
		func(pod *corev1.Pod) error {
			return followPodLogsUntilComplete(srcCfg, srcClient, pod.Name, pod.Namespace, "rclone", log, nil, false)
		},
	)

	fmt.Fprintf(os.Stderr, "\nSummary\n-------\n")
	fmt.Fprintf(os.Stderr, "PVC data copy: succeeded (indirect via cloud storage)\n")
	fmt.Fprintf(os.Stderr, "Done.\n")

	return nil
}

// cleanupCloudStorage runs the [5/6] cleanup step (skipped when --keep-cloud-data
// is set), reporting progress to out. The transfer has already succeeded, so a
// cleanup failure is logged as "failed (non-fatal)" and never returned as an error.
//
// cleanup and followLog are passed as functions so the failure paths can be
// unit-tested without a cluster.
func (t *TransferPVCCommand) cleanupCloudStorage(out io.Writer, step string, cleanup func() (*corev1.Pod, error), followLog func(pod *corev1.Pod) error) {
	// Progress writes to out are best-effort; a failed status write must not
	// affect the transfer outcome, so the error is intentionally ignored.
	status := func(msg string) { _, _ = io.WriteString(out, msg) }

	status(step + " Cleaning up cloud storage ...\n")
	if t.KeepCloudData {
		status(step + " Cleaning up cloud storage ... skipped (--keep-cloud-data)\n")
		return
	}
	cleanupPod, err := cleanup()
	if err != nil {
		t.log.Printf("WARN: cloud storage cleanup failed to start: %v", err)
		status(step + " Cleaning up cloud storage ... failed (non-fatal)\n")
		return
	}
	if err := followLog(cleanupPod); err != nil {
		t.log.Printf("WARN: cloud storage cleanup failed: %v", err)
		status(step + " Cleaning up cloud storage ... failed (non-fatal)\n")
		return
	}
	status(step + " Cleaning up cloud storage ... ok\n")
}

// existingDownloadPVC returns the PVC that a --download-only invocation will
// restore into. Unlike a complete indirect transfer, download-only must never
// create the PVC: the caller applies the rendered PVC manifest beforehand.
func (t *TransferPVCCommand) existingDownloadPVC(ctx context.Context, c client.Client) (*corev1.PersistentVolumeClaim, error) {
	pvc := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{Namespace: t.PVC.Namespace.destination, Name: t.PVC.Name.destination}
	if err := c.Get(ctx, key, pvc); err != nil {
		if errors.IsNotFound(err) {
			return nil, fmt.Errorf("destination PVC %s must exist before --download-only; apply the rendered PVC manifest, wait for it to be ready, then retry", key)
		}
		return nil, fmt.Errorf("getting destination PVC %s for --download-only: %w", key, err)
	}
	if pvc.DeletionTimestamp != nil {
		return nil, fmt.Errorf("destination PVC %s is terminating; wait for deletion to complete before --download-only", key)
	}
	pod, err := getActivePodUsingPVC(c, pvc.Namespace, pvc.Name)
	if err != nil {
		return nil, fmt.Errorf("checking whether destination PVC %s is in use: %w", key, err)
	}
	if pod != nil {
		return nil, fmt.Errorf("destination PVC %s is in use by pod %q; scale it down before --download-only", key, pod.Name)
	}
	return pvc, nil
}

func (t *TransferPVCCommand) deleteTempRcloneSecret(c client.Client, secretName, namespace, side string) {
	if err := c.Delete(context.TODO(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
	}); err != nil && !errors.IsNotFound(err) {
		t.log.Warnf("Failed to delete temp rclone config secret %q in %s namespace %q: %v", secretName, side, namespace, err)
	}
}

// hasRcloneSection reports whether configData contains an INI section with the
// given name. It deliberately examines section-header lines rather than using
// a whole-file substring search, so comments and ordinary setting values may
// safely mention a section name.
func hasRcloneSection(configData []byte, name string) bool {
	header := "[" + name + "]"
	for i, line := range strings.Split(string(configData), "\n") {
		// A UTF-8 BOM is permitted at the start of an INI file, but it is not
		// whitespace, so strings.TrimSpace does not remove it.
		if i == 0 {
			line = strings.TrimPrefix(line, "\uFEFF")
		}
		line = strings.TrimSpace(line)
		if line == header {
			return true
		}

		// INI permits a comment after a section header. Do not accept a prefix
		// such as "[encrypted]-backup" as the generated "encrypted" remote.
		if strings.HasPrefix(line, header) {
			remainder := strings.TrimSpace(strings.TrimPrefix(line, header))
			if strings.HasPrefix(remainder, "#") || strings.HasPrefix(remainder, ";") {
				return true
			}
		}
	}
	return false
}

func followPodLogsUntilComplete(restCfg *rest.Config, c client.Client, podName, namespace, containerName string, log *logrus.Logger, destinationPVC *corev1.PersistentVolumeClaim, downloadOnly bool) error {
	clientset, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		log.Debugf("Failed to create clientset: %v", err)
		return fmt.Errorf("failed to create clientset: %w", err)
	}

	// Wait for pod to be running (podStartTimeout catches ImagePullBackOff, Unschedulable, etc.)
	startCtx, startCancel := context.WithTimeout(context.TODO(), podStartTimeout)
	defer startCancel()
	if err := wait.PollUntilContextCancel(startCtx, 3*time.Second, true, func(ctx context.Context) (bool, error) {
		pod := &corev1.Pod{}
		if err := c.Get(ctx, client.ObjectKey{Name: podName, Namespace: namespace}, pod); err != nil {
			return false, nil
		}
		switch pod.Status.Phase {
		case corev1.PodRunning, corev1.PodSucceeded, corev1.PodFailed:
			return true, nil
		default:
			if destinationPVC != nil {
				if provisioningErr := destinationPVCProvisioningError(ctx, c, destinationPVC, log); provisioningErr != nil {
					return false, provisioningErr
				}
			}
			return false, nil
		}
	}); err != nil {
		// Attach startup diagnostics to both the early provisioning-failure return
		// and the timeout (issue #997): when the PVC reports a missing storage class
		// before the timeout we still return early, but the remediation hint must
		// reach the user either way.
		diag := podStartupDiagnostics(c, podName, namespace, containerName, destinationPVC, downloadOnly, log)
		if err != context.DeadlineExceeded {
			if diag != "" {
				return fmt.Errorf("waiting for pod %s/%s to start: %w\n%s", namespace, podName, err, diag)
			}
			return fmt.Errorf("waiting for pod %s/%s to start: %w", namespace, podName, err)
		}
		log.Debugf("Timed out waiting for pod %s/%s to start: %v", namespace, podName, err)
		if diag != "" {
			return fmt.Errorf("timed out waiting for pod %s/%s to start: %w\n%s", namespace, podName, err, diag)
		}
		return fmt.Errorf("timed out waiting for pod %s/%s to start: %w", namespace, podName, err)
	}

	// Follow logs — also capture output to detect rclone transfer stats
	req := clientset.CoreV1().Pods(namespace).GetLogs(podName, &corev1.PodLogOptions{
		Container: containerName,
		Follow:    true,
	})
	stream, err := req.Stream(context.TODO())
	if err != nil {
		log.Debugf("Failed to stream logs for pod %s/%s: %v", namespace, podName, err)
		// Add the container termination reason as context, but keep the stream
		// error, since a non-empty reason (e.g. Completed, OOMKilled) is not
		// proof of a startup failure.
		if reason := podTerminationReason(c, podName, namespace, containerName, log); reason != "" {
			return fmt.Errorf("failed to stream logs for pod %s/%s (%s): %w", namespace, podName, reason, err)
		}
		return fmt.Errorf("failed to stream logs for pod %s/%s: %w", namespace, podName, err)
	}
	defer func() {
		if closeErr := stream.Close(); closeErr != nil {
			log.Warnf("Failed to close log stream for pod %s/%s: %v", namespace, podName, closeErr)
		}
	}()

	var logOutput strings.Builder
	buf := make([]byte, 4096)
	for {
		n, readErr := stream.Read(buf)
		if n > 0 {
			if _, writeErr := os.Stderr.Write(buf[:n]); writeErr != nil {
				log.Debugf("Failed to write logs for pod %s/%s: %v", namespace, podName, writeErr)
				return fmt.Errorf("failed to write logs for pod %s/%s: %w", namespace, podName, writeErr)
			}
			logOutput.Write(buf[:n])
		}
		if readErr != nil {
			break
		}
	}

	// Check final pod status — wait for terminal state in case the log stream
	// ended before the pod completed (e.g. network interruption).
	waitCtx, waitCancel := context.WithTimeout(context.TODO(), 2*time.Minute)
	defer waitCancel()
	var podFailed bool
	if err := wait.PollUntilContextCancel(waitCtx, 3*time.Second, true, func(ctx context.Context) (bool, error) {
		pod := &corev1.Pod{}
		if err := c.Get(ctx, client.ObjectKey{Name: podName, Namespace: namespace}, pod); err != nil {
			log.Debugf("Failed to get pod status for %s/%s: %v", namespace, podName, err)
			return false, fmt.Errorf("failed to get pod status: %w", err)
		}
		switch pod.Status.Phase {
		case corev1.PodSucceeded:
			return true, nil
		case corev1.PodFailed:
			podFailed = true
			return true, nil
		default:
			return false, nil
		}
	}); err != nil {
		log.Errorf("Failed waiting for pod %s/%s terminal state: %v", namespace, podName, err)
		return err
	}

	if podFailed {
		// Surface the container termination reason before the deferred cleanup
		// deletes the pod
		if terminationMsg := podTerminationReason(c, podName, namespace, containerName, log); terminationMsg != "" {
			return checkRclonePartialSuccess(logOutput.String(), podName, namespace, log, terminationMsg)
		}
		return checkRclonePartialSuccess(logOutput.String(), podName, namespace, log)
	}
	return nil
}

// podTerminationReason fetches the pod and returns its container termination
// reason, or "" if the pod cannot be read or has no reason recorded. It is used
// on paths where the pod object is not already in hand (e.g. when log streaming
// fails because the container never started).
func podTerminationReason(c client.Client, podName, namespace, containerName string, log *logrus.Logger) string {
	// Best-effort lookup: bound it so a wedged API server cannot block error
	// reporting or delay the deferred pod cleanup.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pod := &corev1.Pod{}
	if err := c.Get(ctx, client.ObjectKey{Name: podName, Namespace: namespace}, pod); err != nil {
		log.Debugf("Failed to get pod %s/%s to capture termination reason: %v", namespace, podName, err)
		return ""
	}
	return captureTerminationReason(pod, containerName)
}

// captureTerminationReason extracts the termination reason and message from a
// pod's named container status.
func captureTerminationReason(pod *corev1.Pod, containerName string) string {
	if pod == nil || len(pod.Status.ContainerStatuses) == 0 {
		return ""
	}

	var containerStatus *corev1.ContainerStatus
	for i := range pod.Status.ContainerStatuses {
		if pod.Status.ContainerStatuses[i].Name == containerName {
			containerStatus = &pod.Status.ContainerStatuses[i]
			break
		}
	}
	if containerStatus == nil {
		return ""
	}

	if containerStatus.State.Waiting != nil && containerStatus.State.Waiting.Reason != "" {
		return strings.TrimSpace(fmt.Sprintf("container waiting: %s: %s",
			containerStatus.State.Waiting.Reason, containerStatus.State.Waiting.Message))
	}
	if containerStatus.State.Terminated != nil && containerStatus.State.Terminated.Reason != "" {
		return strings.TrimSpace(fmt.Sprintf("container terminated: %s: %s",
			containerStatus.State.Terminated.Reason, containerStatus.State.Terminated.Message))
	}
	return ""
}

// podStartupDiagnostics gathers best-effort state about a mover pod that timed
// out before reaching Running, so the error explains why instead of only naming
// the pod (issue #997): pod phase and PodScheduled condition, container waiting
// reasons, each referenced PVC's binding status and storage class, recent
// Warning events, and a storage-class remediation hint when a referenced storage
// class is missing. The hint adapts to downloadOnly: a full transfer is told to
// re-run with --dest-storage-class, while --download-only (which never creates the
// destination PVC) is told to recreate the pre-created PVC from its manifest.
//
// Every read is best-effort and bounded by a short context, so an RBAC denial or
// slow API server only shrinks the report. Returns "" when nothing is collected.
func podStartupDiagnostics(c client.Client, podName, namespace, containerName string, destinationPVC *corev1.PersistentVolumeClaim, downloadOnly bool, log *logrus.Logger) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var lines []string

	// PVC names referenced for diagnostics, in a stable order and starting with
	// the known destination PVC so it is reported even if the pod cannot be read.
	var pvcNames []string
	seenPVC := map[string]bool{}
	addPVC := func(name string) {
		if name == "" || seenPVC[name] {
			return
		}
		seenPVC[name] = true
		pvcNames = append(pvcNames, name)
	}
	if destinationPVC != nil {
		addPVC(destinationPVC.Name)
	}

	pod := &corev1.Pod{}
	var podUID types.UID
	if err := c.Get(ctx, client.ObjectKey{Name: podName, Namespace: namespace}, pod); err != nil {
		log.Debugf("Cannot read pod %s/%s for startup diagnostics: %v", namespace, podName, err)
	} else {
		podUID = pod.UID
		lines = append(lines, fmt.Sprintf("pod phase: %s", pod.Status.Phase))
		for _, cond := range pod.Status.Conditions {
			if cond.Type != corev1.PodScheduled {
				continue
			}
			line := fmt.Sprintf("scheduled: %s", cond.Status)
			if cond.Reason != "" {
				line += fmt.Sprintf(" (%s)", cond.Reason)
			}
			if cond.Message != "" {
				line += ": " + cond.Message
			}
			lines = append(lines, line)
		}
		lines = append(lines, containerWaitingReasons(pod)...)
		for _, vol := range pod.Spec.Volumes {
			if vol.PersistentVolumeClaim != nil {
				addPVC(vol.PersistentVolumeClaim.ClaimName)
			}
		}
	}

	// Binding status and storage class of each referenced PVC.
	pvcObjs := map[string]*corev1.PersistentVolumeClaim{}
	for _, name := range pvcNames {
		pvc := &corev1.PersistentVolumeClaim{}
		if err := c.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, pvc); err != nil {
			log.Debugf("Cannot read PVC %s/%s for startup diagnostics: %v", namespace, name, err)
			continue
		}
		pvcObjs[name] = pvc
		lines = append(lines, fmt.Sprintf("PVC %s: phase=%s storageClass=%s",
			name, pvc.Status.Phase, storageClassLabel(pvc)))
	}

	// Recent Warning events on the pod and its PVCs.
	if events := warningEvents(ctx, c, namespace, podName, podUID, pvcObjs, log); len(events) > 0 {
		lines = append(lines, "warning events:")
		for _, e := range events {
			lines = append(lines, "  - "+e)
		}
	}

	// Hint for an unbound PVC with a missing storage class (download-only skips
	// --dest-storage-class, which can't change a pre-created PVC).
	destPVCName := ""
	if destinationPVC != nil {
		destPVCName = destinationPVC.Name
	}
	if hint := storageClassHint(ctx, c, pvcObjs, destPVCName, downloadOnly, log); hint != "" {
		lines = append(lines, "hint: "+hint)
	}

	if len(lines) == 0 {
		return ""
	}
	return "diagnostics:\n  " + strings.Join(lines, "\n  ")
}

// containerWaitingReasons returns one line per container (init or regular) stuck
// in Waiting with a reason, e.g. "container rclone waiting: ContainerCreating".
// These are the states that keep a pod out of Running.
func containerWaitingReasons(pod *corev1.Pod) []string {
	var out []string
	report := func(kind string, statuses []corev1.ContainerStatus) {
		for _, cs := range statuses {
			if cs.State.Waiting == nil || cs.State.Waiting.Reason == "" {
				continue
			}
			line := fmt.Sprintf("%s %s waiting: %s", kind, cs.Name, cs.State.Waiting.Reason)
			if msg := strings.TrimSpace(cs.State.Waiting.Message); msg != "" {
				line += ": " + msg
			}
			out = append(out, line)
		}
	}
	report("init container", pod.Status.InitContainerStatuses)
	report("container", pod.Status.ContainerStatuses)
	return out
}

// storageClassLabel renders a PVC's requested storage class for diagnostics,
// distinguishing an unset class (uses the cluster default) from an explicit
// empty string (opts out of dynamic provisioning).
func storageClassLabel(pvc *corev1.PersistentVolumeClaim) string {
	if pvc.Spec.StorageClassName == nil {
		return "(default)"
	}
	if *pvc.Spec.StorageClassName == "" {
		return `"" (none)`
	}
	return fmt.Sprintf("%q", *pvc.Spec.StorageClassName)
}

// warningEvents returns recent Warning event messages ("Reason: Message") for
// the pod and the given PVCs, newest first and capped. It queries by field
// selector (the pod's UID and each PVC name) rather than listing every event in
// the namespace, which can be large and slow in a busy one. Results are filtered
// in-process for attribution; a failed query is logged and skipped so partial
// diagnostics still return.
func warningEvents(ctx context.Context, c client.Client, namespace, podName string, podUID types.UID, pvcs map[string]*corev1.PersistentVolumeClaim, log *logrus.Logger) []string {
	var candidates []corev1.Event
	collect := func(field, value string) {
		list := &corev1.EventList{}
		if err := c.List(ctx, list, client.InNamespace(namespace), client.MatchingFields{field: value}); err != nil {
			log.Debugf("Cannot list events in %s by %s=%s for startup diagnostics: %v", namespace, field, value, err)
			return
		}
		candidates = append(candidates, list.Items...)
	}

	// A known pod UID identifies exactly this pod's events. Without one (the pod
	// read failed) we can't attribute any pod event, so we skip the pod query.
	if podUID != "" {
		collect("involvedObject.uid", string(podUID))
	}
	// PVCs are queried by name, not UID, so provisioner events that omit the
	// involvedObject UID are still found; the UID check in matches() then drops
	// any event that belongs to a different (e.g. prior) PVC of the same name.
	// Names are sorted for deterministic output.
	pvcNames := make([]string, 0, len(pvcs))
	for name := range pvcs {
		pvcNames = append(pvcNames, name)
	}
	sort.Strings(pvcNames)
	for _, name := range pvcNames {
		collect("involvedObject.name", name)
	}

	matches := func(obj corev1.ObjectReference) bool {
		if obj.Namespace != "" && obj.Namespace != namespace {
			return false
		}
		if obj.Kind == "Pod" && obj.Name == podName {
			// Require a known pod UID and an exact match so events from a prior
			// pod of the same name (or UID-less events we can't attribute) are
			// rejected. When the pod read failed, podUID is "" and no pod event
			// can be attributed, so none are accepted.
			return podUID != "" && obj.UID == podUID
		}
		if obj.Kind == "PersistentVolumeClaim" {
			if pvc, ok := pvcs[obj.Name]; ok {
				return obj.UID == "" || obj.UID == pvc.UID
			}
		}
		return false
	}

	relevant := make([]corev1.Event, 0, len(candidates))
	for _, e := range candidates {
		if e.Type == corev1.EventTypeWarning && matches(e.InvolvedObject) {
			relevant = append(relevant, e)
		}
	}
	sort.SliceStable(relevant, func(i, j int) bool {
		return eventTime(relevant[i]).After(eventTime(relevant[j]))
	})

	const maxEvents = 5
	seen := map[string]bool{}
	var out []string
	for _, e := range relevant {
		msg := strings.TrimSpace(fmt.Sprintf("%s: %s", e.Reason, e.Message))
		if msg == "" || seen[msg] {
			continue
		}
		seen[msg] = true
		out = append(out, msg)
		if len(out) == maxEvents {
			break
		}
	}
	return out
}

// eventTime returns an event's last-seen time, preferring Series.LastObservedTime
// (the authoritative last occurrence for repeated events under the newer API, and
// potentially newer than LastTimestamp), then falling back to LastTimestamp,
// EventTime, and finally the creation time.
func eventTime(e corev1.Event) time.Time {
	if e.Series != nil && !e.Series.LastObservedTime.IsZero() {
		return e.Series.LastObservedTime.Time
	}
	if !e.LastTimestamp.IsZero() {
		return e.LastTimestamp.Time
	}
	if !e.EventTime.IsZero() {
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

// destRemediation warns that a PVC's storage class is immutable, so
// --dest-storage-class only applies to a newly created PVC; an existing one must be
// remediated by hand (confirm it is the right PVC before replacing it).
const destRemediation = "; the existing destination PVC's storage class cannot be changed in place, so remediate it by hand (confirm it's the right PVC before replacing it) before retrying"

// storageClassHint suggests fixes when an unbound PVC requests a missing storage
// class, naming each affected PVC and the classes that do exist. Only the
// destination PVC (matched by destPVCName) gets destination-specific guidance and
// the identity caution; other PVCs (e.g. a source PVC) get only a bare
// "class not found" line. When downloadOnly is true the hint skips
// --dest-storage-class (which can't change a pre-created PVC) and says to recreate
// it from its manifest. When the storage classes can't be listed (e.g. a
// namespace-scoped caller lacks cluster-scoped list permission) it falls back to
// storageClassHintWithoutList rather than staying silent. Returns "" when every PVC
// is bound or names a real class.
func storageClassHint(ctx context.Context, c client.Client, pvcs map[string]*corev1.PersistentVolumeClaim, destPVCName string, downloadOnly bool, log *logrus.Logger) string {
	// Non-empty class requested by each still-unbound PVC, keyed by PVC name.
	requested := map[string]string{}
	for name, pvc := range pvcs {
		if pvc.Status.Phase == corev1.ClaimBound {
			continue
		}
		if pvc.Spec.StorageClassName != nil && *pvc.Spec.StorageClassName != "" {
			requested[name] = *pvc.Spec.StorageClassName
		}
	}
	if len(requested) == 0 {
		return ""
	}

	scList := &storagev1.StorageClassList{}
	if err := c.List(ctx, scList); err != nil {
		// A namespace-scoped caller commonly lacks permission to list cluster-scoped
		// storage classes. We still know which PVC requested which class, so give the
		// mode-aware fix instead of staying silent.
		log.Debugf("Cannot list storage classes for startup diagnostics: %v", err)
		return storageClassHintWithoutList(requested, destPVCName, downloadOnly)
	}
	existing := map[string]bool{}
	var available []string
	for _, sc := range scList.Items {
		existing[sc.Name] = true
		name := sc.Name
		if sc.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" {
			name += " (default)"
		}
		available = append(available, name)
	}
	sort.Strings(available)

	// PVCs whose requested class is absent, in a stable order by PVC name.
	var missing []string
	for name, class := range requested {
		if !existing[class] {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	sort.Strings(missing)

	var hints []string
	for _, name := range missing {
		class := fmt.Sprintf("%q", requested[name])
		if name == destPVCName {
			switch {
			case downloadOnly && len(available) == 0:
				hints = append(hints, fmt.Sprintf("destination PVC %q requests missing storage class %s and none are defined; in --download-only mode crane doesn't create the destination PVC, so --dest-storage-class won't help; it reuses the pre-created PVC — recreate it from its manifest with a valid class (make sure you delete the broken destination PVC, not another one)",
					name, class))
			case downloadOnly:
				hints = append(hints, fmt.Sprintf("destination PVC %q requests missing storage class %s; in --download-only mode crane doesn't create the destination PVC, so --dest-storage-class won't help; it reuses the pre-created PVC — recreate it from its manifest with one of: %s (make sure you delete the broken destination PVC, not another one)",
					name, class, strings.Join(available, ", ")))
			case len(available) == 0:
				hints = append(hints, fmt.Sprintf("destination PVC %q requests storage class %s which does not exist, and no storage classes are defined on the destination cluster%s",
					name, class, destRemediation))
			default:
				hints = append(hints, fmt.Sprintf("destination PVC %q requests storage class %s which does not exist; for a full indirect transfer, re-run with --dest-storage-class set to one of: %s%s",
					name, class, strings.Join(available, ", "), destRemediation))
			}
			continue
		}
		// Non-destination (e.g. source) PVC: identify it without implying
		// --dest-storage-class can fix it.
		if len(available) == 0 {
			hints = append(hints, fmt.Sprintf("PVC %q requests storage class %s which does not exist, and no storage classes are defined on the cluster",
				name, class))
		} else {
			hints = append(hints, fmt.Sprintf("PVC %q requests storage class %s which does not exist; the cluster defines: %s",
				name, class, strings.Join(available, ", ")))
		}
	}
	return strings.Join(hints, "; ")
}

// storageClassHintWithoutList builds guidance when the storage classes can't be
// listed (typically a namespace-scoped caller without cluster-scoped list
// permission). Without the list it can neither confirm the requested class is
// missing nor name alternatives, so it flags the class as unverifiable and, for
// the destination PVC, gates the destructive recovery (recreating or replacing
// the PVC) on the caller first confirming the class is actually missing. requested
// maps each still-unbound PVC name to the non-empty class it requests.
func storageClassHintWithoutList(requested map[string]string, destPVCName string, downloadOnly bool) string {
	names := make([]string, 0, len(requested))
	for name := range requested {
		names = append(names, name)
	}
	sort.Strings(names)

	const unverifiable = ", which may not exist on the cluster (couldn't list storage classes to confirm; the caller may lack permission)"

	var hints []string
	for _, name := range names {
		class := fmt.Sprintf("%q", requested[name])
		switch {
		case name == destPVCName && downloadOnly:
			hints = append(hints, fmt.Sprintf("destination PVC %q requests storage class %s%s; in --download-only mode crane doesn't create the destination PVC, so --dest-storage-class won't help; it reuses the pre-created PVC — first confirm whether that class exists, and only if it is missing recreate it from its manifest with a valid class (make sure you delete the broken destination PVC, not another one)",
				name, class, unverifiable))
		case name == destPVCName:
			hints = append(hints, fmt.Sprintf("destination PVC %q requests storage class %s%s; for a full indirect transfer, first confirm whether that class exists, and only if it is missing re-run with --dest-storage-class set to an existing class%s",
				name, class, unverifiable, destRemediation))
		default:
			hints = append(hints, fmt.Sprintf("PVC %q requests storage class %s%s",
				name, class, unverifiable))
		}
	}
	return strings.Join(hints, "; ")
}

// checkRclonePartialSuccess examines rclone output when the pod exits non-zero.
// rclone treats permission-denied on a single unreadable directory (e.g., MongoDB's
// .mongodb) as a fatal sync error even though all data files transferred successfully.
// This function detects that case and treats it as success when files were transferred.
// It returns an error only when no files were transferred or the failure is not
// a permission issue.
func checkRclonePartialSuccess(output, podName, namespace string, log *logrus.Logger, terminationReasons ...string) error {
	// Parse the last "Transferred: N / M, P%" file count line
	var lastTransferred, lastTotal int
	fileCountFound := false
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "Transferred:") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 4 {
			continue
		}
		// Skip byte-count lines (contain B, KiB, MiB, GiB units)
		if strings.ContainsAny(parts[1], "BMKGi") {
			continue
		}
		var n, m int
		if _, err := fmt.Sscanf(parts[1], "%d", &n); err != nil {
			continue
		}
		// parts[2] is "/" separator, parts[3] is total with possible comma
		totalStr := strings.TrimRight(parts[3], ",")
		if _, err := fmt.Sscanf(totalStr, "%d", &m); err != nil {
			continue
		}
		lastTransferred = n
		lastTotal = m
		fileCountFound = true
	}

	// Build a termination detail suffix from the first non-empty reason, if any.
	terminationDetail := ""
	if len(terminationReasons) > 0 && terminationReasons[0] != "" {
		terminationDetail = " (" + terminationReasons[0] + ")"
	}

	if !fileCountFound {
		log.Debugf("Pod %s/%s failed: no file count found in rclone output", namespace, podName)
		return fmt.Errorf("pod %s/%s failed%s", namespace, podName, terminationDetail)
	}

	if lastTransferred == 0 && lastTotal > 0 {
		log.Debugf("Pod %s/%s: rclone transferred 0 of %d files", namespace, podName, lastTotal)
		return fmt.Errorf("pod %s/%s: rclone transferred 0 of %d files — all files may be unreadable (check UID/permissions)%s",
			namespace, podName, lastTotal, terminationDetail)
	}

	hasPermissionError := strings.Contains(output, "permission denied")
	if lastTransferred > 0 && hasPermissionError {
		log.Printf("WARN: rclone completed with permission errors (unreadable files/directories skipped), %d of %d files transferred",
			lastTransferred, lastTotal)
		return nil
	}

	log.Debugf("Pod %s/%s failed", namespace, podName)
	return fmt.Errorf("pod %s/%s failed%s", namespace, podName, terminationDetail)
}

func (t *TransferPVCCommand) validateRcloneConfigSecret(secretName string, srcClient, destClient client.Client) error {
	if srcClient != nil {
		if err := t.validateRcloneConfigSecretOnCluster(secretName, srcClient, t.PVC.Namespace.source, "source"); err != nil {
			return err
		}
	}
	if destClient != nil {
		if err := t.validateRcloneConfigSecretOnCluster(secretName, destClient, t.PVC.Namespace.destination, "destination"); err != nil {
			return err
		}
	}
	return nil
}

func (t *TransferPVCCommand) validateRcloneConfigSecretOnCluster(secretName string, c client.Client, namespace, side string) error {
	secret := &corev1.Secret{}
	if err := c.Get(context.TODO(), client.ObjectKey{Name: secretName, Namespace: namespace}, secret); err != nil {
		return fmt.Errorf("rclone config secret %q (namespace %q, %s cluster): %w", secretName, namespace, side, err)
	}
	if len(bytes.TrimSpace(secret.Data["rclone.conf"])) == 0 {
		return fmt.Errorf("rclone config secret %q in namespace %q on %s cluster is missing the rclone.conf key or it is empty", secretName, namespace, side)
	}
	return nil
}

func (t *TransferPVCCommand) createTempRcloneSecretFromData(c client.Client, namespace string, configData []byte, labelPVCName string) (string, error) {
	log := t.log
	secretName := fmt.Sprintf("crane-rclone-config-%s", getValidatedResourceName(t.PVC.Name.source))

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":          "crane",
				"app.kubernetes.io/component":     "indirect-transfer",
				"app.kubernetes.io/managed-by":    "crane",
				"app.konveyor.io/created-for-pvc": getValidatedResourceName(labelPVCName),
			},
		},
		Data: map[string][]byte{
			"rclone.conf": configData,
		},
	}

	err := c.Create(context.TODO(), secret)
	if errors.IsAlreadyExists(err) {
		existing := &corev1.Secret{}
		if getErr := c.Get(context.TODO(), client.ObjectKey{Name: secretName, Namespace: namespace}, existing); getErr != nil {
			log.Debugf("Failed to get existing rclone secret %q: %v", secretName, getErr)
			return "", fmt.Errorf("failed to get existing rclone secret: %w", getErr)
		}
		existing.Data = secret.Data
		if updateErr := c.Update(context.TODO(), existing); updateErr != nil {
			log.Debugf("Failed to update rclone secret %q: %v", secretName, updateErr)
			return "", fmt.Errorf("failed to update rclone secret: %w", updateErr)
		}
	} else if err != nil {
		log.Debugf("Failed to create rclone secret %q: %v", secretName, err)
		return "", fmt.Errorf("failed to create rclone secret: %w", err)
	}

	return secretName, nil
}

// generateCryptSection creates the [encrypted] crypt overlay section for rclone.conf
// with an auto-generated password. The password is random per transfer — encryption
// is for data-in-transit in the bucket, not long-term storage.
func generateCryptSection(cloudStoragePath string, log *logrus.Logger) (string, error) {
	password := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, password); err != nil {
		log.Debugf("Failed to generate encryption password: %v", err)
		return "", fmt.Errorf("failed to generate encryption password: %w", err)
	}

	obscured, err := rcloneObscure(base64.RawURLEncoding.EncodeToString(password), log)
	if err != nil {
		return "", fmt.Errorf("failed to obscure encryption password: %w", err)
	}

	return indirect.BuildCryptSection(cloudStoragePath, obscured)
}

// rcloneObscure encodes a plaintext password in rclone's obscured format.
// This is AES-CTR with rclone's well-known key, identical to "rclone obscure".
func rcloneObscure(plaintext string, log *logrus.Logger) (string, error) {
	key := []byte{
		0x9c, 0x93, 0x5b, 0x48, 0x73, 0x0a, 0x55, 0x4d,
		0x6b, 0xfd, 0x7c, 0x63, 0xc8, 0x86, 0xa9, 0x2b,
		0xd3, 0x90, 0x19, 0x8e, 0xb8, 0x12, 0x8a, 0xfb,
		0xf4, 0xde, 0x16, 0x2b, 0x8b, 0x95, 0xf6, 0x38,
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		log.Errorf("Failed to create AES cipher: %v", err)
		return "", err
	}
	ciphertext := make([]byte, aes.BlockSize+len(plaintext))
	iv := ciphertext[:aes.BlockSize]
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		log.Errorf("Failed to generate IV: %v", err)
		return "", err
	}
	stream := cipher.NewCTR(block, iv)
	stream.XORKeyStream(ciphertext[aes.BlockSize:], []byte(plaintext))
	return base64.RawURLEncoding.EncodeToString(ciphertext), nil
}
