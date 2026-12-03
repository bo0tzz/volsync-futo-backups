//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	volsyncv1alpha1 "github.com/backube/volsync/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/futo-org/volsync-futo-backups/internal/controller"
	"github.com/futo-org/volsync-futo-backups/internal/futo"
)

const syncTimeout = 5 * time.Minute

func eventually(t *testing.T, timeout time.Duration, check func() error) {
	t.Helper()
	if err := poll(context.Background(), timeout, check); err != nil {
		t.Fatal(err)
	}
}

// consistently fails the test if check fails within duration.
func consistently(t *testing.T, duration time.Duration, check func() error) {
	t.Helper()
	var failed error
	_ = wait.PollUntilContextTimeout(context.Background(), time.Second, duration, true, func(context.Context) (bool, error) {
		failed = check()
		return failed != nil, nil
	})
	if failed != nil {
		t.Fatal(failed)
	}
}

func create(t *testing.T, o client.Object) {
	t.Helper()
	if err := k8s.Create(context.Background(), o); err != nil {
		t.Fatalf("creating %s: %v", o.GetName(), err)
	}
}

// newNamespace creates a namespace whose movers run as root, so they can read whatever the test wrote. Its
// name is random, and so is the endpoint name of every Secret in it. A failed test leaves it for debugging.
func newNamespace(t *testing.T) string {
	t.Helper()
	name := "e2e-" + rand.String(6)
	create(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:        name,
		Annotations: map[string]string{volsyncv1alpha1.PrivilegedMoversNamespaceAnnotation: "true"},
	}})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("leaving namespace %s", name)
			return
		}
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
		if err := client.IgnoreNotFound(k8s.Delete(context.Background(), ns)); err != nil {
			t.Errorf("deleting namespace %s: %v", name, err)
		}
	})
	return name
}

func claim(t *testing.T, namespace, name string) {
	t.Helper()
	create(t, &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("100Mi")}},
		},
	})
}

// writeFile writes content to the file "file" in the claim.
func writeFile(t *testing.T, namespace, claim, content string) {
	t.Helper()
	shell(t, namespace, claim, "printf %s '"+content+"' > /data/file")
}

// readFile returns the content of the file "file" in the claim.
func readFile(t *testing.T, namespace, claim string) string {
	t.Helper()
	return shell(t, namespace, claim, "cat /data/file")
}

// shell runs script in a pod with the claim mounted at /data, and returns its output.
func shell(t *testing.T, namespace, claim, script string) string {
	t.Helper()
	return runPod(t, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "shell-" + rand.String(6)},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{{
				Name:         "shell",
				Image:        "busybox:1.37",
				Command:      []string{"sh", "-c", script},
				VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
			}},
			Volumes: []corev1.Volume{{
				Name:         "data",
				VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}},
			}},
		},
	})
}

// snapshots returns how many snapshots the repository behind the Secret has, as restic lists them with the
// Secret's credential.
func snapshots(t *testing.T, namespace, secret string) int {
	t.Helper()
	out := runPod(t, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "restic-" + rand.String(6)},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{{
				Name:    "restic",
				Image:   "quay.io/backube/volsync:0.17.0",
				Command: []string{"restic", "snapshots", "--json", "--no-cache", "--no-lock"},
				EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: secret}}}},
			}},
		},
	})
	// The logs have restic's stderr too; the list is its last line.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var list []json.RawMessage
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &list); err != nil {
		t.Fatalf("restic snapshots: %v: %s", err, out)
	}
	return len(list)
}

// runPod runs the pod to completion, deletes it, and returns its output.
func runPod(t *testing.T, pod *corev1.Pod) string {
	t.Helper()
	ctx := context.Background()
	create(t, pod)
	defer func() {
		if err := k8s.Delete(ctx, pod); err != nil {
			t.Errorf("deleting pod %s: %v", pod.Name, err)
		}
	}()
	eventually(t, 2*time.Minute, func() error {
		if err := k8s.Get(ctx, client.ObjectKeyFromObject(pod), pod); err != nil {
			return err
		}
		switch pod.Status.Phase {
		case corev1.PodSucceeded, corev1.PodFailed:
			return nil
		}
		return fmt.Errorf("pod %s is %s", pod.Name, pod.Status.Phase)
	})
	logs, err := clientset.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{}).DoRaw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pod.Status.Phase != corev1.PodSucceeded {
		t.Fatalf("pod %s failed: %s", pod.Name, logs)
	}
	return string(logs)
}

func optedIn() map[string]string {
	return map[string]string{controller.AnnotationEnabled: "true"}
}

// source creates an opted-in ReplicationSource that backs up the claim to repository when triggered, and then
// forgets all but the last two snapshots and prunes. It starts paused: VolSync doesn't watch Secrets, and backs
// off for up to 16 minutes while the Secret is missing.
func source(t *testing.T, namespace, name, claim, repository string) *volsyncv1alpha1.ReplicationSource {
	t.Helper()
	rs := &volsyncv1alpha1.ReplicationSource{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Annotations: optedIn()},
		Spec: volsyncv1alpha1.ReplicationSourceSpec{
			SourcePVC: claim,
			Paused:    true,
			Restic: &volsyncv1alpha1.ReplicationSourceResticSpec{
				Repository:                     repository,
				ReplicationSourceVolumeOptions: volsyncv1alpha1.ReplicationSourceVolumeOptions{CopyMethod: volsyncv1alpha1.CopyMethodDirect},
				Retain:                         &volsyncv1alpha1.ResticRetainPolicy{Last: ptr.To("2")},
				PruneIntervalDays:              ptr.To[int32](0),
			},
		},
	}
	create(t, rs)
	return rs
}

// destination creates an opted-in ReplicationDestination that restores repository into the claim when
// triggered. It starts paused, like source.
func destination(t *testing.T, namespace, name, claim, repository string) *volsyncv1alpha1.ReplicationDestination {
	t.Helper()
	rd := &volsyncv1alpha1.ReplicationDestination{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Annotations: optedIn()},
		Spec: volsyncv1alpha1.ReplicationDestinationSpec{
			Paused: true,
			Restic: &volsyncv1alpha1.ReplicationDestinationResticSpec{
				Repository: repository,
				ReplicationDestinationVolumeOptions: volsyncv1alpha1.ReplicationDestinationVolumeOptions{
					CopyMethod:     volsyncv1alpha1.CopyMethodDirect,
					DestinationPVC: ptr.To(claim),
				},
			},
		},
	}
	create(t, rd)
	return rd
}

// backup triggers the source and waits for the backup to succeed.
func backup(t *testing.T, rs *volsyncv1alpha1.ReplicationSource, trigger string) {
	t.Helper()
	ctx := context.Background()
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(rs), rs); err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(rs.DeepCopy())
	rs.Spec.Paused = false
	rs.Spec.Trigger = &volsyncv1alpha1.ReplicationSourceTriggerSpec{Manual: trigger}
	if err := k8s.Patch(ctx, rs, patch); err != nil {
		t.Fatal(err)
	}
	eventually(t, syncTimeout, func() error {
		if err := k8s.Get(ctx, client.ObjectKeyFromObject(rs), rs); err != nil {
			return err
		}
		if s := rs.Status; s == nil || s.LastManualSync != trigger {
			var mover *volsyncv1alpha1.MoverStatus
			if s != nil {
				mover = s.LatestMoverStatus
			}
			return fmt.Errorf("backup %s of %s/%s hasn't finished%s", trigger, rs.Namespace, rs.Name, moverStatus(mover))
		}
		return nil
	})
	if s := rs.Status.LatestMoverStatus; s == nil || s.Result != volsyncv1alpha1.MoverResultSuccessful {
		t.Fatalf("backup %s of %s/%s failed%s", trigger, rs.Namespace, rs.Name, moverStatus(s))
	}
}

// restore triggers the destination and waits for the restore to succeed.
func restore(t *testing.T, rd *volsyncv1alpha1.ReplicationDestination, trigger string) {
	t.Helper()
	ctx := context.Background()
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(rd), rd); err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(rd.DeepCopy())
	rd.Spec.Paused = false
	rd.Spec.Trigger = &volsyncv1alpha1.ReplicationDestinationTriggerSpec{Manual: trigger}
	if err := k8s.Patch(ctx, rd, patch); err != nil {
		t.Fatal(err)
	}
	eventually(t, syncTimeout, func() error {
		if err := k8s.Get(ctx, client.ObjectKeyFromObject(rd), rd); err != nil {
			return err
		}
		if s := rd.Status; s == nil || s.LastManualSync != trigger {
			var mover *volsyncv1alpha1.MoverStatus
			if s != nil {
				mover = s.LatestMoverStatus
			}
			return fmt.Errorf("restore %s of %s/%s hasn't finished%s", trigger, rd.Namespace, rd.Name, moverStatus(mover))
		}
		return nil
	})
	if s := rd.Status.LatestMoverStatus; s == nil || s.Result != volsyncv1alpha1.MoverResultSuccessful {
		t.Fatalf("restore %s of %s/%s failed%s", trigger, rd.Namespace, rd.Name, moverStatus(s))
	}
}

func moverStatus(s *volsyncv1alpha1.MoverStatus) string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf("; last mover %s:\n%s", s.Result, s.Logs)
}

func getSecret(namespace, name string) (*corev1.Secret, error) {
	var secret corev1.Secret
	err := k8s.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: name}, &secret)
	return &secret, err
}

// ready waits until the operator has written the Secret and marked it Ready, and returns it.
func ready(t *testing.T, namespace, name string) *corev1.Secret {
	t.Helper()
	var secret *corev1.Secret
	eventually(t, 2*time.Minute, func() error {
		var err error
		if secret, err = getSecret(namespace, name); err != nil {
			return err
		}
		if status := secret.Annotations[controller.AnnotationStatus]; status != controller.StatusReady {
			return fmt.Errorf("secret %s/%s is %q", namespace, name, status)
		}
		return nil
	})
	if got := string(secret.Data["RESTIC_REPOSITORY"]); got != resticRepository {
		t.Errorf("RESTIC_REPOSITORY = %q, want %q", got, resticRepository)
	}
	if got := string(secret.Data["RESTIC_PASSWORD"]); got != resticPassword {
		t.Errorf("RESTIC_PASSWORD = %q, want the shared password", got)
	}
	if got, want := string(secret.Data["RESTIC_REST_USERNAME"]), endpointName(namespace, name); got != want {
		t.Errorf("RESTIC_REST_USERNAME = %q, want %q", got, want)
	}
	return secret
}

func endpointName(namespace, secret string) string {
	return clusterName + "_" + namespace + "_" + secret
}

// endpoints returns the standalone's endpoints by name.
func endpoints(t *testing.T) map[string]futo.Endpoint {
	t.Helper()
	ctx := context.Background()
	api, err := openStandalone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer api.close()
	list, err := api.ListEndpoints(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]futo.Endpoint, len(list.Endpoints))
	for _, e := range list.Endpoints {
		byName[e.Name] = e
	}
	return byName
}

// repositories returns the IDs of the account's repositories that have name.
func repositories(t *testing.T, name string) []string {
	t.Helper()
	ctx := context.Background()
	api, err := openStandalone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer api.close()
	all, err := api.ListRepositories(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range all {
		if r.Name == name {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// hasEvent checks that the object got an event with reason.
func hasEvent(namespace, object, reason string) error {
	events, err := clientset.EventsV1().Events(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		return err
	}
	var seen []string
	for _, e := range events.Items {
		if e.Regarding.Name == object {
			if e.Reason == reason {
				return nil
			}
			seen = append(seen, e.Reason)
		}
	}
	return fmt.Errorf("no %s event on %s/%s, only %s", reason, namespace, object, strings.Join(seen, ", "))
}

// scale sets the deployment's replicas and waits for it to settle.
func scale(t *testing.T, namespace, name string, replicas int32) {
	t.Helper()
	ctx := context.Background()
	s, err := clientset.AppsV1().Deployments(namespace).GetScale(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s.Spec.Replicas = replicas
	if _, err := clientset.AppsV1().Deployments(namespace).UpdateScale(ctx, name, s, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	deployment, err := clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	selector, err := metav1.LabelSelectorAsSelector(deployment.Spec.Selector)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 3*time.Minute, func() error {
		if err := deploymentReady(ctx, namespace, name); err != nil {
			return err
		}
		pods, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
		if err != nil {
			return err
		}
		if n := int32(len(pods.Items)); n != replicas {
			return fmt.Errorf("%d pods of %s/%s, want %d", n, namespace, name, replicas)
		}
		return nil
	})
}

// deletePods deletes the pods matching selector and waits until they're gone.
func deletePods(t *testing.T, namespace, selector string) {
	t.Helper()
	ctx := context.Background()
	pods, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pods.Items {
		if err := clientset.CoreV1().Pods(namespace).Delete(ctx, p.Name, metav1.DeleteOptions{}); client.IgnoreNotFound(err) != nil {
			t.Fatal(err)
		}
	}
	eventually(t, 2*time.Minute, func() error {
		for _, p := range pods.Items {
			_, err := clientset.CoreV1().Pods(namespace).Get(ctx, p.Name, metav1.GetOptions{})
			if err == nil {
				return fmt.Errorf("pod %s/%s is still there", namespace, p.Name)
			}
			if !apierrors.IsNotFound(err) {
				return err
			}
		}
		return nil
	})
}

// failRepositoryListings makes FUTO Backups fail to list repositories, while everything else, creating them
// included, still works, until the returned function or the test's cleanup restores it.
func failRepositoryListings(t *testing.T) func() {
	t.Helper()
	ctx := context.Background()
	restore := func() {
		if err := execIn(ctx, "futo", "app=yucca-gateway", "rm", "-f", "/fault/list-repositories"); err != nil {
			t.Errorf("restoring repository listings: %v", err)
		}
	}
	t.Cleanup(restore)
	if err := execIn(ctx, "futo", "app=yucca-gateway", "touch", "/fault/list-repositories"); err != nil {
		t.Fatal(err)
	}
	return restore
}

// deleteEndpoint deletes an endpoint from the standalone, which the operator never does.
func deleteEndpoint(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	api, err := openStandalone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer api.close()
	target := api.BaseURL + "/api/futo-backups/restic-endpoint/" + url.PathEscape(id)
	if err := call(ctx, http.MethodDelete, target, apiKeyHeader(api.APIKey), nil, nil); err != nil {
		t.Fatal(err)
	}
}

// probe checks a credential against the standalone's listener.
func probe(t *testing.T, name, secret string) futo.Probe {
	t.Helper()
	ctx := context.Background()
	base, stop, err := forward(ctx, operatorNamespace, "app.kubernetes.io/name="+standaloneName, 22677)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	listener, err := futo.ListenerFromRepository("rest:"+base+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := listener.Probe(ctx, name, secret)
	return result
}

// restoreInto restores the namespace's data-restic repository into the claim, and checks that the file in it
// is want.
func restoreInto(t *testing.T, namespace, claim, want string) {
	t.Helper()
	restore(t, destination(t, namespace, "restore", claim, "data-restic"), "1")
	if got := readFile(t, namespace, claim); got != want {
		t.Errorf("restored %q, want %q", got, want)
	}
}

// breakRepository points the Secret elsewhere, and waits for the operator to repair it.
func breakRepository(t *testing.T, namespace, name string) {
	t.Helper()
	ctx := context.Background()
	secret, err := getSecret(namespace, name)
	if err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(secret.DeepCopy())
	secret.Data["RESTIC_REPOSITORY"] = []byte("rest:http://elsewhere/")
	if err := k8s.Patch(ctx, secret, patch); err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Minute, func() error {
		secret, err := getSecret(namespace, name)
		if err != nil {
			return err
		}
		if got := string(secret.Data["RESTIC_REPOSITORY"]); got != resticRepository {
			return fmt.Errorf("RESTIC_REPOSITORY is still %q", got)
		}
		return nil
	})
}
