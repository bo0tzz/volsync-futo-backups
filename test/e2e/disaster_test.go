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

	"github.com/futo-org/volsync-futo-backups/internal/controller"
	"github.com/futo-org/volsync-futo-backups/internal/decide"
	"github.com/futo-org/volsync-futo-backups/internal/futo"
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
	// Only the new operator can repair this, so the checks below see what it decided.
	breakRepository(t, ns, "data-restic")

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
	t.Cleanup(func() { scale(t, "futo", "yucca-api", 1) })
	scale(t, "futo", "yucca-api", 0)

	ns := newNamespace(t)
	claim(t, ns, "data")
	writeFile(t, ns, "data", "during")
	rs := source(t, ns, "data", "data", "data-restic")
	// Longer than the operator's create hold-off and resync period.
	consistently(t, 20*time.Second, func() error {
		if _, err := getSecret(ns, "data-restic"); err == nil {
			return errors.New("the Secret was written while FUTO's API was down")
		}
		return nil
	})

	scale(t, "futo", "yucca-api", 1)
	ready(t, ns, "data-restic")
	backup(t, rs, "1")
	if ids := repositories(t, endpointName(ns, "data-restic")); len(ids) != 1 {
		t.Errorf("repositories %v, want one", ids)
	}
}

// TestListingFailureNeverCreates loses a Secret and its endpoint while FUTO Backups can create repositories but
// not list them: the operator creates nothing, and then attaches the repository that has the name.
func TestListingFailureNeverCreates(t *testing.T) {
	ns := newNamespace(t)
	claim(t, ns, "data")
	writeFile(t, ns, "data", "listed")
	rs := source(t, ns, "data", "data", "data-restic")
	old := ready(t, ns, "data-restic")
	backup(t, rs, "1")
	name := endpointName(ns, "data-restic")

	attachable := lookupNewRepository(t, nil)
	restore := failRepositoryListings(t)
	lookupNewRepository(t, attachable)
	deleteEndpoint(t, old.Annotations[controller.AnnotationEndpointID])
	if err := k8s.Delete(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	// Longer than the operator's create hold-off and resync period.
	consistently(t, 20*time.Second, func() error {
		if _, err := getSecret(ns, "data-restic"); !apierrors.IsNotFound(err) {
			return fmt.Errorf("the Secret was written while repositories couldn't be listed: %v", err)
		}
		return nil
	})
	if _, ok := endpoints(t)[name]; ok {
		t.Fatal("an endpoint was created while repositories couldn't be listed")
	}

	restore()
	secret := ready(t, ns, "data-restic")
	if got, want := secret.Annotations[controller.AnnotationRepositoryID], old.Annotations[controller.AnnotationRepositoryID]; got != want {
		t.Errorf("repository %q, want %q", got, want)
	}
	eventually(t, 30*time.Second, func() error { return hasEvent(ns, "data", "RepositoryAttached") })
	if ids := repositories(t, name); len(ids) != 1 {
		t.Errorf("repositories %v, want one", ids)
	}
	claim(t, ns, "restored")
	restoreInto(t, ns, "restored", "listed")
}

// TestCredentialRotatedElsewhere changes an endpoint's secret behind the operator's back, as restoring the
// standalone's database from an older backup would: once the Secret's credential has been rejected for a
// while, the operator rotates the endpoint again, and backups go on.
func TestCredentialRotatedElsewhere(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ns := newNamespace(t)
	claim(t, ns, "data")
	writeFile(t, ns, "data", "before")
	rs := source(t, ns, "data", "data", "data-restic")
	old := ready(t, ns, "data-restic")
	backup(t, rs, "1")

	api, err := openStandalone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere, err := api.RotateSecret(ctx, old.Annotations[controller.AnnotationEndpointID])
	api.close()
	if err != nil {
		t.Fatal(err)
	}
	rotatedAt := time.Now()

	// The operator only counts a credential as wrong after rejections over at least a minute.
	eventually(t, 4*time.Minute, func() error {
		secret, err := getSecret(ns, "data-restic")
		if err != nil {
			return err
		}
		password := string(secret.Data["RESTIC_REST_PASSWORD"])
		if password == string(old.Data["RESTIC_REST_PASSWORD"]) || password == elsewhere.Secret {
			return fmt.Errorf("not rotated yet; status %q", secret.Annotations[controller.AnnotationStatus])
		}
		return nil
	})
	if waited := time.Since(rotatedAt); waited < time.Minute {
		t.Errorf("rotated %s after the credential stopped working, before it could have been rejected for a minute", waited)
	}
	secret := ready(t, ns, "data-restic")
	for _, key := range []string{controller.AnnotationEndpointID, controller.AnnotationRepositoryID} {
		if got, want := secret.Annotations[key], old.Annotations[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	eventually(t, 30*time.Second, func() error { return hasEvent(ns, "data", "EndpointRotated") })

	claim(t, ns, "restored")
	restoreInto(t, ns, "restored", "before")
	writeFile(t, ns, "data", "after")
	backup(t, rs, "2")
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

	t.Cleanup(func() { recoverStandalone(t) })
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
	scale(t, operatorNamespace, standaloneName, 0)
	if err := execIn(ctx, operatorNamespace, standaloneDatabase, "psql", "-c", "DROP DATABASE app WITH (FORCE)", "-c", "CREATE DATABASE app OWNER app"); err != nil {
		t.Fatal(err)
	}

	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: operatorNamespace, Name: standaloneVolume}}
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
	createStandaloneVolume(t)
	scale(t, operatorNamespace, standaloneName, 1)
}

// recoverStandalone brings the standalone back, with a volume and a connection, whatever state a failed test
// left it in.
func recoverStandalone(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := execIn(ctx, operatorNamespace, standaloneDatabase, "sh", "-c",
		`psql -tAc "SELECT 1 FROM pg_database WHERE datname = 'app'" | grep -q 1 || psql -c "CREATE DATABASE app OWNER app"`); err != nil {
		t.Fatal(err)
	}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: operatorNamespace, Name: standaloneVolume}}
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(pvc), pvc); apierrors.IsNotFound(err) {
		createStandaloneVolume(t)
	} else if err != nil {
		t.Fatal(err)
	}
	scale(t, operatorNamespace, standaloneName, 1)
	if err := connect(ctx); err != nil {
		t.Fatal(err)
	}
}

func createStandaloneVolume(t *testing.T) {
	t.Helper()
	create(t, &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: operatorNamespace, Name: standaloneVolume},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
		},
	})
}

// lookupNewRepository runs the operator's decision for a name no repository has, on the standalone's real
// answers. Without attachable, it lists everything now, and checks the operator would create the repository,
// and returns the attachable repositories. With attachable from before FUTO Backups began failing to list
// repositories, it checks that the full listing the standalone gives now stops the operator from creating
// one, even though the attachable listing came through.
func lookupNewRepository(t *testing.T, attachable []futo.Repository) []futo.Repository {
	t.Helper()
	ctx := context.Background()
	api, err := openStandalone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer api.close()
	endpoints, err := api.ListEndpoints(ctx)
	if err != nil {
		t.Fatal(err)
	}
	healthy := attachable == nil
	if healthy {
		if attachable, err = api.ListAttachableRepositories(ctx); err != nil {
			t.Fatal(err)
		}
	}
	all, err := api.ListRepositories(ctx)
	if err != nil {
		if healthy {
			t.Fatal(err)
		}
		t.Logf("listing all repositories failed outright: %v", err)
		return attachable
	}
	action := decide.Decide(decide.Facts{
		Name:            "e2e_nobody_nothing",
		HasSource:       true,
		Endpoints:       endpoints.Endpoints,
		Attachable:      attachable,
		All:             all,
		AttachableAfter: attachable,
		EndpointsAfter:  endpoints.Endpoints,
	})
	switch {
	case healthy && action.Kind != decide.Create:
		t.Fatalf("with every listing healthy the operator would %+v, not create", action)
	case !healthy && (action.Kind != decide.Refuse || action.Refusal.Reason != decide.ReasonIncompleteListing):
		t.Fatalf("the full listing while it fails, %+v, leads to %+v, not an incomplete listing", all, action)
	}
	return attachable
}
