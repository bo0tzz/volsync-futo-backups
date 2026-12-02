//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bo0tzz/volsync-futo-backups/internal/controller"
)

// TestOperatorRestart restarts the operator: it neither rotates working credentials nor creates endpoints.
func TestOperatorRestart(t *testing.T) {
	ns := newNamespace(t)
	claim(t, ns, "data")
	writeFile(t, ns, "data", "before")
	rs := source(t, ns, "data", "data", "data-restic")
	old := ready(t, ns, "data-restic")
	backup(t, rs, "1")
	before := endpoints(t)

	deletePods(t, operatorNamespace, "app.kubernetes.io/name="+operatorName)
	if err := operatorReady(context.Background()); err != nil {
		t.Fatal(err)
	}

	writeFile(t, ns, "data", "after")
	backup(t, rs, "2")
	secret := ready(t, ns, "data-restic")
	if string(secret.Data["RESTIC_REST_PASSWORD"]) != string(old.Data["RESTIC_REST_PASSWORD"]) {
		t.Error("the credential was rotated")
	}
	if after := endpoints(t); len(after) != len(before) {
		t.Errorf("%d endpoints after the restart, %d before", len(after), len(before))
	}
}

// TestCloudOutageNeverCreates takes FUTO's API down: a new source gets no repository until it's back, and then
// exactly one.
func TestCloudOutageNeverCreates(t *testing.T) {
	scale(t, "futo", "yucca-api", 0)
	t.Cleanup(func() { scale(t, "futo", "yucca-api", 1) })

	ns := newNamespace(t)
	claim(t, ns, "data")
	writeFile(t, ns, "data", "during")
	rs := source(t, ns, "data", "data", "data-restic")
	// Longer than the operator's create hold-off and resync period.
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := getSecret(ns, "data-restic"); err == nil {
			t.Fatal("the Secret was written while FUTO's API was down")
		}
		time.Sleep(time.Second)
	}

	scale(t, "futo", "yucca-api", 1)
	ready(t, ns, "data-restic")
	backup(t, rs, "1")
	if ids := repositories(t, endpointName(ns, "data-restic")); len(ids) != 1 {
		t.Errorf("repositories %v, want one", ids)
	}
}

// TestStandaloneReinstalled loses the standalone's database and volume, and connects a new one to the same
// account. A Secret that survived gets its repository back; so does a namespace that lost everything but its
// data in FUTO Backups, as after rebuilding the cluster.
func TestStandaloneReinstalled(t *testing.T) {
	kept := newNamespace(t)
	claim(t, kept, "data")
	writeFile(t, kept, "data", "kept")
	keptSource := source(t, kept, "data", "data", "data-restic")
	keptSecret := ready(t, kept, "data-restic")
	backup(t, keptSource, "1")

	rebuilt := newNamespace(t)
	claim(t, rebuilt, "data")
	writeFile(t, rebuilt, "data", "rebuilt")
	rebuiltSource := source(t, rebuilt, "data", "data", "data-restic")
	rebuiltSecret := ready(t, rebuilt, "data-restic")
	backup(t, rebuiltSource, "1")

	reinstallStandalone(t)
	ctx := context.Background()
	for _, o := range []client.Object{rebuiltSource, rebuiltSecret} {
		if err := k8s.Delete(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if err := connect(ctx); err != nil {
		t.Fatal(err)
	}

	eventually(t, 2*time.Minute, func() error {
		secret, err := getSecret(kept, "data-restic")
		if err != nil {
			return err
		}
		if secret.Annotations[controller.AnnotationEndpointID] == keptSecret.Annotations[controller.AnnotationEndpointID] {
			return fmt.Errorf("secret %s/data-restic still has the old endpoint; status %q", kept, secret.Annotations[controller.AnnotationStatus])
		}
		return nil
	})
	secret := ready(t, kept, "data-restic")
	if got, want := secret.Annotations[controller.AnnotationRepositoryID], keptSecret.Annotations[controller.AnnotationRepositoryID]; got != want {
		t.Errorf("repository %q, want %q", got, want)
	}
	claim(t, kept, "restored")
	restore(t, destination(t, kept, "restore", "restored", "data-restic"), "1")
	if got := readFile(t, kept, "restored"); got != "kept" {
		t.Errorf("restored %q, want %q", got, "kept")
	}
	writeFile(t, kept, "data", "kept again")
	backup(t, keptSource, "2")

	claim(t, rebuilt, "restored")
	rd := destination(t, rebuilt, "restore", "restored", "data-restic")
	secret = ready(t, rebuilt, "data-restic")
	if got, want := secret.Annotations[controller.AnnotationRepositoryID], rebuiltSecret.Annotations[controller.AnnotationRepositoryID]; got != want {
		t.Errorf("repository %q, want %q", got, want)
	}
	eventually(t, 30*time.Second, func() error { return hasEvent(rebuilt, "restore", "RepositoryAttached") })
	restore(t, rd, "1")
	if got := readFile(t, rebuilt, "restored"); got != "rebuilt" {
		t.Errorf("restored %q, want %q", got, "rebuilt")
	}

	for _, ns := range []string{kept, rebuilt} {
		if ids := repositories(t, endpointName(ns, "data-restic")); len(ids) != 1 {
			t.Errorf("repositories %v for %s, want one", ids, ns)
		}
	}
}

// reinstallStandalone replaces the standalone's database and volume with empty ones.
func reinstallStandalone(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	scale(t, operatorNamespace, "standalone", 0)
	deletePods(t, operatorNamespace, "app=standalone-db")
	scale(t, operatorNamespace, "standalone-db", 1)

	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: operatorNamespace, Name: "standalone-data"}}
	if err := k8s.Delete(ctx, pvc); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Minute, func() error {
		err := k8s.Get(ctx, client.ObjectKeyFromObject(pvc), pvc)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err == nil {
			return errors.New("the standalone's volume is still there")
		}
		return err
	})
	create(t, &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: operatorNamespace, Name: "standalone-data"},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
		},
	})
	scale(t, operatorNamespace, "standalone", 1)
}
