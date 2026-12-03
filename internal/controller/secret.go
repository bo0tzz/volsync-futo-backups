package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
)

// writeSecret creates or updates the Secret to hold the credential. RESTIC_PASSWORD is only written when the
// Secret has none.
func (r *Reconciler) writeSecret(ctx context.Context, key types.NamespacedName, existing *corev1.Secret, g *group, e *env, endpoint futo.Endpoint, credential, status string) error {
	data := map[string][]byte{
		keyRepository: []byte(e.listener.ResticRepository()),
		keyUsername:   []byte(endpoint.Name),
		keySecret:     []byte(credential),
	}
	annotations := map[string]string{
		AnnotationEndpointName: endpoint.Name,
		AnnotationEndpointID:   endpoint.ID,
		AnnotationRepositoryID: endpoint.RepositoryID,
		AnnotationStatus:       status,
	}

	if existing == nil {
		data[keyPassword] = []byte(e.password)
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:        key.Name,
				Namespace:   key.Namespace,
				Labels:      map[string]string{LabelManagedBy: ManagedBy},
				Annotations: annotations,
			},
			Type: corev1.SecretTypeOpaque,
			Data: data,
		}
		if err := r.Create(ctx, secret); err != nil {
			return fmt.Errorf("creating Secret %s: %w", key, err)
		}
		return nil
	}

	secret := existing.DeepCopy()
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	for k, v := range annotations {
		secret.Annotations[k] = v
	}
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	for k, v := range data {
		secret.Data[k] = v
	}
	switch password := string(secret.Data[keyPassword]); {
	case password == "":
		secret.Data[keyPassword] = []byte(e.password)
	case password != e.password:
		r.event(g, corev1.EventTypeWarning, reasonPasswordDiffers, fmt.Sprintf("Secret %s keeps its RESTIC_PASSWORD, which differs from the configured restic password", key.Name))
	}
	if equality.Semantic.DeepEqual(secret, existing) {
		return nil
	}
	if err := r.Update(ctx, secret); err != nil {
		return fmt.Errorf("updating Secret %s: %w", key, err)
	}
	return nil
}

// patchStatus records status on the managed Secret, if it exists.
func (r *Reconciler) patchStatus(ctx context.Context, key types.NamespacedName, status string) error {
	var secret corev1.Secret
	if err := r.Get(ctx, key, &secret); err != nil {
		return client.IgnoreNotFound(err)
	}
	if secret.Labels[LabelManagedBy] != ManagedBy || secret.Annotations[AnnotationStatus] == status {
		return nil
	}
	patch := client.MergeFromWithOptions(secret.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	secret.Annotations[AnnotationStatus] = status
	return r.Patch(ctx, &secret, patch)
}
