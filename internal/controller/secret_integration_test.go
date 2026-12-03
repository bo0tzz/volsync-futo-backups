//go:build integration

package controller_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/futo-org/volsync-futo-backups/internal/controller"
	"github.com/futo-org/volsync-futo-backups/internal/futo/futotest"
	"github.com/futo-org/volsync-futo-backups/internal/track"
)

func endpointName(namespace, secret string) string {
	return cluster + "_" + namespace + "_" + secret
}

func TestCreatesRepository(t *testing.T) {
	ns := newNamespace(t)
	create(t, source(ns, "app", "app-restic", optIn(nil)))

	secret := ready(t, ns, "app-restic")
	name := endpointName(ns, "app-restic")
	e := endpoint(name)
	if e == nil {
		t.Fatalf("no endpoint %q", name)
	}
	want := map[string]string{
		"RESTIC_REPOSITORY":    standalone.ResticRepository(),
		"RESTIC_REST_USERNAME": name,
		"RESTIC_PASSWORD":      password,
	}
	for k, v := range want {
		if got := string(secret.Data[k]); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if secret.Labels[controller.LabelManagedBy] != controller.ManagedBy {
		t.Errorf("labels = %v", secret.Labels)
	}
	if secret.Annotations[controller.AnnotationEndpointID] != e.ID || secret.Annotations[controller.AnnotationRepositoryID] != e.RepositoryID {
		t.Errorf("annotations = %v, endpoint %+v", secret.Annotations, e)
	}
	if len(secret.OwnerReferences) != 0 {
		t.Errorf("owner references = %v", secret.OwnerReferences)
	}
	eventually(t, func() error { return hasEvent(ns, "app", "CreatingRepository") })
}

func TestAttachesExistingRepository(t *testing.T) {
	ns := newNamespace(t)
	name := endpointName(ns, "app-restic")
	repo := standalone.AddRepository(futotest.Repository{Name: name, Initialized: true})
	create(t, destination(ns, "app-dst", "app-restic", optIn(nil)))

	secret := ready(t, ns, "app-restic")
	if got := secret.Annotations[controller.AnnotationRepositoryID]; got != repo {
		t.Errorf("repository = %q, want %q", got, repo)
	}
	if e := endpoint(name); e == nil || e.RepositoryID != repo {
		t.Errorf("endpoint = %+v", e)
	}
	eventually(t, func() error { return hasEvent(ns, "app-dst", "RepositoryAttached") })
}

func TestRestoreOnlyNeverCreates(t *testing.T) {
	ns := newNamespace(t)
	create(t, destination(ns, "app-dst", "app-restic", optIn(nil)))

	eventually(t, func() error { return hasEvent(ns, "app-dst", "NoRepositoryToRestore") })
	consistently(t, func() error {
		if e := endpoint(endpointName(ns, "app-restic")); e != nil {
			return fmt.Errorf("created endpoint %+v", e)
		}
		if _, err := getSecret(ns, "app-restic"); !apierrors.IsNotFound(err) {
			return fmt.Errorf("secret: %v", err)
		}
		return nil
	})
}

func TestNotOptedIn(t *testing.T) {
	ns := newNamespace(t)
	create(t, source(ns, "app", "app-restic", nil))
	consistently(t, func() error {
		if _, err := getSecret(ns, "app-restic"); !apierrors.IsNotFound(err) {
			return fmt.Errorf("secret: %v", err)
		}
		return nil
	})
}

func TestUnmanagedSecretIsLeftAlone(t *testing.T) {
	ns := newNamespace(t)
	create(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "app-restic", Namespace: ns},
		StringData: map[string]string{"RESTIC_REPOSITORY": "s3:somewhere", "RESTIC_PASSWORD": "theirs"},
	})
	create(t, source(ns, "app", "app-restic", optIn(nil)))

	eventually(t, func() error { return hasEvent(ns, "app", "SecretNotManaged") })
	consistently(t, func() error {
		secret, err := getSecret(ns, "app-restic")
		if err != nil {
			return err
		}
		if string(secret.Data["RESTIC_REPOSITORY"]) != "s3:somewhere" || len(secret.Annotations) != 0 {
			return fmt.Errorf("secret changed: %v %v", secret.Annotations, secret.Data)
		}
		if e := endpoint(endpointName(ns, "app-restic")); e != nil {
			return fmt.Errorf("created endpoint %+v", e)
		}
		return nil
	})
}

func TestRecreatesDeletedSecret(t *testing.T) {
	ns := newNamespace(t)
	create(t, source(ns, "app", "app-restic", optIn(nil)))
	first := ready(t, ns, "app-restic")
	rotations := standalone.Calls("rotate")

	if err := k8s.Delete(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	var second *corev1.Secret
	eventually(t, func() error {
		var err error
		if second, err = getSecret(ns, "app-restic"); err != nil {
			return err
		}
		if second.UID == first.UID {
			return errors.New("not recreated yet")
		}
		return works(second)
	})
	if second.Annotations[controller.AnnotationRepositoryID] != first.Annotations[controller.AnnotationRepositoryID] {
		t.Errorf("moved from repository %s to %s", first.Annotations[controller.AnnotationRepositoryID], second.Annotations[controller.AnnotationRepositoryID])
	}
	if standalone.Calls("rotate") != rotations+1 {
		t.Errorf("rotations = %d, want 1", standalone.Calls("rotate")-rotations)
	}
	if works(first) == nil {
		t.Error("the old credential still works")
	}
}

func TestRotatesWrongCredential(t *testing.T) {
	ns := newNamespace(t)
	src := source(ns, "app", "app-restic", optIn(nil))
	create(t, src)
	before := ready(t, ns, "app-restic")
	name := endpointName(ns, "app-restic")

	standalone.RotateOutOfBand(name)
	if works(before) == nil {
		t.Fatal("the old credential still works after an out-of-band rotation")
	}
	// Rejections must span a minute of the tracker's clock before the credential counts as wrong.
	for range track.ConfirmProbes {
		touch(t, src)
		time.Sleep(time.Second)
		clock.Step(track.ConfirmAfter)
	}
	touch(t, src)
	after := ready(t, ns, "app-restic")
	if string(after.Data["RESTIC_REST_PASSWORD"]) == string(before.Data["RESTIC_REST_PASSWORD"]) {
		t.Error("credential unchanged")
	}
	eventually(t, func() error { return hasEvent(ns, "app", "EndpointRotated") })
}

func TestKeepsPasswordOfExistingSecret(t *testing.T) {
	ns := newNamespace(t)
	src := source(ns, "app", "app-restic", optIn(nil))
	create(t, src)
	secret := ready(t, ns, "app-restic")

	patch := client.MergeFrom(secret.DeepCopy())
	secret.Data["RESTIC_PASSWORD"] = []byte("older")
	if err := k8s.Patch(context.Background(), secret, patch); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error { return hasEvent(ns, "app", "PasswordDiffers") })
	secret, err := getSecret(ns, "app-restic")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(secret.Data["RESTIC_PASSWORD"]); got != "older" {
		t.Errorf("RESTIC_PASSWORD = %q", got)
	}
}

func TestRepairsEditedSecret(t *testing.T) {
	ns := newNamespace(t)
	create(t, source(ns, "app", "app-restic", optIn(nil)))
	secret := ready(t, ns, "app-restic")

	patch := client.MergeFrom(secret.DeepCopy())
	secret.Data["RESTIC_REPOSITORY"] = []byte("rest:http://elsewhere/")
	delete(secret.Data, "RESTIC_REST_USERNAME")
	if err := k8s.Patch(context.Background(), secret, patch); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		secret, err := getSecret(ns, "app-restic")
		if err != nil {
			return err
		}
		if string(secret.Data["RESTIC_REPOSITORY"]) != standalone.ResticRepository() {
			return errors.New("RESTIC_REPOSITORY not repaired")
		}
		return works(secret)
	})
}

func TestTwoSourcesAreRefused(t *testing.T) {
	ns := newNamespace(t)
	// The operator sees both sources at once, or it would rightly give the first one a repository.
	create(t, source(ns, "two", "app-restic", nil))
	create(t, source(ns, "one", "app-restic", optIn(nil)))

	eventually(t, func() error { return hasEvent(ns, "one", "MultipleSources") })
	consistently(t, func() error {
		if e := endpoint(endpointName(ns, "app-restic")); e != nil {
			return fmt.Errorf("created endpoint %+v", e)
		}
		return nil
	})
}

func TestSharedEndpointCopiesCredential(t *testing.T) {
	first, second := newNamespace(t), newNamespace(t)
	shared := map[string]string{controller.AnnotationEndpointName: "shared-" + first}
	create(t, source(first, "app", "app-restic", optIn(shared)))
	a := ready(t, first, "app-restic")
	rotations := standalone.Calls("rotate")

	create(t, destination(second, "app-dst", "app-restic", optIn(shared)))
	b := ready(t, second, "app-restic")
	if string(a.Data["RESTIC_REST_PASSWORD"]) != string(b.Data["RESTIC_REST_PASSWORD"]) {
		t.Error("the second Secret has another credential")
	}
	if standalone.Calls("rotate") != rotations {
		t.Error("the endpoint was rotated instead of copying the credential")
	}
	if err := works(a); err != nil {
		t.Errorf("the first Secret stopped working: %v", err)
	}
}

func TestPinnedRepositoryIsNeverReplaced(t *testing.T) {
	ns := newNamespace(t)
	create(t, source(ns, "app", "app-restic", optIn(map[string]string{controller.AnnotationRepositoryID: "missing"})))

	eventually(t, func() error { return hasEvent(ns, "app", "RepositoryNotFound") })
	consistently(t, func() error {
		if e := endpoint(endpointName(ns, "app-restic")); e != nil {
			return fmt.Errorf("created endpoint %+v", e)
		}
		return nil
	})
}

func TestRecordedRepositoryIsNeverReplaced(t *testing.T) {
	ns := newNamespace(t)
	create(t, source(ns, "app", "app-restic", optIn(nil)))
	secret := ready(t, ns, "app-restic")
	name := endpointName(ns, "app-restic")
	standalone.DeleteEndpoint(name)
	standalone.RenameRepository(secret.Annotations[controller.AnnotationRepositoryID], "renamed")
	touch(t, secret)

	eventually(t, func() error {
		e := endpoint(name)
		if e == nil {
			return errors.New("no endpoint yet")
		}
		if e.RepositoryID != secret.Annotations[controller.AnnotationRepositoryID] {
			return fmt.Errorf("endpoint serves %s, not the recorded repository", e.RepositoryID)
		}
		return nil
	})
	ready(t, ns, "app-restic")
}

func TestCloudOutageNeverCreates(t *testing.T) {
	ns := newNamespace(t)
	standalone.Set(func(s *futotest.Server) { s.CloudDown = true })
	t.Cleanup(func() { standalone.Set(func(s *futotest.Server) { s.CloudDown = false }) })
	src := source(ns, "app", "app-restic", optIn(nil))
	create(t, src)

	consistently(t, func() error {
		if e := endpoint(endpointName(ns, "app-restic")); e != nil {
			return fmt.Errorf("created endpoint %+v", e)
		}
		return nil
	})
	standalone.Set(func(s *futotest.Server) { s.CloudDown = false })
	touch(t, src)
	ready(t, ns, "app-restic")
}

func TestStandaloneWithoutAuthenticationIsRefused(t *testing.T) {
	ns := newNamespace(t)
	standalone.Set(func(s *futotest.Server) { s.RequiresAuthentication = false })
	t.Cleanup(func() { standalone.Set(func(s *futotest.Server) { s.RequiresAuthentication = true }) })
	create(t, source(ns, "app", "app-restic", optIn(nil)))

	consistently(t, func() error {
		if _, err := getSecret(ns, "app-restic"); !apierrors.IsNotFound(err) {
			return fmt.Errorf("secret: %v", err)
		}
		return nil
	})
}

func TestLostCreateIsFoundAgain(t *testing.T) {
	ns := newNamespace(t)
	name := endpointName(ns, "app-restic")
	standalone.Set(func(s *futotest.Server) { s.LoseResponses = 1 })
	t.Cleanup(func() { standalone.Set(func(s *futotest.Server) { s.LoseResponses = 0 }) })
	create(t, source(ns, "app", "app-restic", optIn(nil)))

	secret := ready(t, ns, "app-restic")
	var named []string
	for _, r := range standalone.Repositories() {
		if r.Name == name {
			named = append(named, r.ID)
		}
	}
	if len(named) != 1 || secret.Annotations[controller.AnnotationRepositoryID] != named[0] {
		t.Errorf("repositories named %q: %v, secret has %s", name, named, secret.Annotations[controller.AnnotationRepositoryID])
	}
	if err := hasEvent(ns, "app", "CreatingRepository"); err != nil {
		t.Error(err)
	}
}

func TestLostRotationIsLimited(t *testing.T) {
	ns := newNamespace(t)
	src := source(ns, "app", "app-restic", optIn(nil))
	create(t, src)
	first := ready(t, ns, "app-restic")

	standalone.Set(func(s *futotest.Server) { s.LoseResponses = 1 })
	t.Cleanup(func() { standalone.Set(func(s *futotest.Server) { s.LoseResponses = 0 }) })
	if err := k8s.Delete(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error { return hasEvent(ns, "app", "RotationLimited") })
	rotations := standalone.Calls("rotate")
	consistently(t, func() error {
		if _, err := getSecret(ns, "app-restic"); !apierrors.IsNotFound(err) {
			return fmt.Errorf("secret: %v", err)
		}
		if standalone.Calls("rotate") != rotations {
			return errors.New("rotated again within the hour")
		}
		return nil
	})

	clock.Step(track.RotationInterval)
	touch(t, src)
	ready(t, ns, "app-restic")
}

func TestOptedOutSourceStillWrites(t *testing.T) {
	first, second := newNamespace(t), newNamespace(t)
	shared := map[string]string{controller.AnnotationEndpointName: "solo-" + first}
	a := source(first, "app", "app-restic", optIn(shared))
	create(t, a)
	ready(t, first, "app-restic")

	if err := k8s.Get(context.Background(), client.ObjectKeyFromObject(a), a); err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(a.DeepCopy())
	delete(a.Annotations, controller.AnnotationEnabled)
	if err := k8s.Patch(context.Background(), a, patch); err != nil {
		t.Fatal(err)
	}
	create(t, source(second, "app", "app-restic", optIn(shared)))

	eventually(t, func() error { return hasEvent(second, "app", "MultipleSources") })
	consistently(t, func() error {
		if _, err := getSecret(second, "app-restic"); !apierrors.IsNotFound(err) {
			return fmt.Errorf("secret: %v", err)
		}
		return nil
	})
}

func TestAppendOnlyRepositoryIsRefusedForSources(t *testing.T) {
	ns := newNamespace(t)
	name := endpointName(ns, "app-restic")
	standalone.AddRepository(futotest.Repository{Name: name, AppendOnly: true, Initialized: true})
	create(t, source(ns, "app", "app-restic", optIn(nil)))

	eventually(t, func() error { return hasEvent(ns, "app", "AppendOnly") })
	consistently(t, func() error {
		if e := endpoint(name); e != nil {
			return fmt.Errorf("created endpoint %+v", e)
		}
		return nil
	})
}
