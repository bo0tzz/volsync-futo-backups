//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/futo-org/volsync-futo-backups/internal/controller"
	"github.com/futo-org/volsync-futo-backups/internal/futo"
)

// TestBackupAndRestore backs up a volume through a new repository and restores it into another.
func TestBackupAndRestore(t *testing.T) {
	t.Parallel()
	ns := newNamespace(t)
	claim(t, ns, "data")
	writeFile(t, ns, "data", "first")
	rs := source(t, ns, "data", "data", "data-restic")
	secret := ready(t, ns, "data-restic")

	endpoint, ok := endpoints(t)[endpointName(ns, "data-restic")]
	if !ok {
		t.Fatal("no endpoint")
	}
	if got := secret.Annotations[controller.AnnotationEndpointID]; got != endpoint.ID {
		t.Errorf("endpoint-id = %q, want %q", got, endpoint.ID)
	}
	eventually(t, 30*time.Second, func() error { return hasEvent(ns, "data", "RepositoryCreated") })

	backup(t, rs, "1")
	writeFile(t, ns, "data", "second")
	backup(t, rs, "2")
	writeFile(t, ns, "data", "third")
	backup(t, rs, "3")
	// Each backup forgets all but the last two snapshots and prunes.
	if n := snapshots(t, ns, "data-restic"); n != 2 {
		t.Errorf("%d snapshots, want 2", n)
	}

	claim(t, ns, "restored")
	rd := destination(t, ns, "restore", "restored", "data-restic")
	restore(t, rd, "1")
	if got := readFile(t, ns, "restored"); got != "third" {
		t.Errorf("restored %q, want %q", got, "third")
	}
	if n := len(repositories(t, endpointName(ns, "data-restic"))); n != 1 {
		t.Errorf("%d repositories, want 1", n)
	}
}

// TestSecretIsRecreated deletes a working Secret: the operator writes it again for the same endpoint, and
// backups and restores go on.
func TestSecretIsRecreated(t *testing.T) {
	t.Parallel()
	ns := newNamespace(t)
	claim(t, ns, "data")
	writeFile(t, ns, "data", "before")
	rs := source(t, ns, "data", "data", "data-restic")
	old := ready(t, ns, "data-restic")
	backup(t, rs, "1")

	if err := k8s.Delete(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Minute, func() error {
		secret, err := getSecret(ns, "data-restic")
		if err != nil {
			return err
		}
		if secret.UID == old.UID {
			return errors.New("secret not deleted yet")
		}
		return nil
	})
	secret := ready(t, ns, "data-restic")
	for _, key := range []string{controller.AnnotationEndpointID, controller.AnnotationRepositoryID} {
		if got, want := secret.Annotations[key], old.Annotations[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	// The standalone shows a secret only once, so the endpoint gets a new one.
	if string(secret.Data["RESTIC_REST_PASSWORD"]) == string(old.Data["RESTIC_REST_PASSWORD"]) {
		t.Error("the deleted Secret's credential was written again")
	}
	eventually(t, 30*time.Second, func() error {
		if got := probe(t, endpointName(ns, "data-restic"), string(old.Data["RESTIC_REST_PASSWORD"])); got != futo.ProbeRejected {
			return fmt.Errorf("the old credential is %s", got)
		}
		return nil
	})

	writeFile(t, ns, "data", "after")
	backup(t, rs, "2")
	claim(t, ns, "restored")
	restoreInto(t, ns, "restored", "after")
}

// TestRestoreOnlyNeverCreates checks that a ReplicationDestination alone never gets a new repository.
func TestRestoreOnlyNeverCreates(t *testing.T) {
	t.Parallel()
	ns := newNamespace(t)
	claim(t, ns, "restored")
	destination(t, ns, "restore", "restored", "data-restic")
	eventually(t, time.Minute, func() error {
		return hasEvent(ns, "restore", "NoRepositoryToRestore")
	})
	if _, ok := endpoints(t)[endpointName(ns, "data-restic")]; ok {
		t.Error("an endpoint was created")
	}
	if ids := repositories(t, endpointName(ns, "data-restic")); len(ids) != 0 {
		t.Errorf("repositories %v were created", ids)
	}
	if _, err := getSecret(ns, "data-restic"); err == nil {
		t.Error("a Secret was written")
	}
}
