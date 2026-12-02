package controller

import (
	"context"
	"fmt"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
)

// event records an event on every object naming the Secret.
func (r *Reconciler) event(g *group, eventType, reason, note string) {
	for _, o := range g.objects() {
		r.Recorder.Eventf(o, nil, eventType, reason, "Reconcile", "%s", note)
	}
}

// warnNow writes a Warning event on every object naming the Secret before it returns, unlike event, whose
// events are sent in the background and can be lost.
func (r *Reconciler) warnNow(ctx context.Context, g *group, action, reason, note string) error {
	instance, err := os.Hostname()
	if err != nil {
		instance = "unknown"
	}
	now := time.Now()
	for _, o := range g.objects() {
		gvk, err := apiutil.GVKForObject(o, r.Scheme())
		if err != nil {
			return err
		}
		event := &eventsv1.Event{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s.%x", o.GetName(), now.UnixNano()), Namespace: o.GetNamespace()},
			EventTime:  metav1.NewMicroTime(now),
			Regarding: corev1.ObjectReference{
				APIVersion:      gvk.GroupVersion().String(),
				Kind:            gvk.Kind,
				Namespace:       o.GetNamespace(),
				Name:            o.GetName(),
				UID:             o.GetUID(),
				ResourceVersion: o.GetResourceVersion(),
			},
			ReportingController: ManagedBy,
			ReportingInstance:   ManagedBy + "-" + instance,
			Action:              action,
			Reason:              reason,
			Note:                note,
			Type:                corev1.EventTypeWarning,
		}
		if err := r.Create(ctx, event); err != nil {
			return fmt.Errorf("recording %s on %s: %w", reason, o.GetName(), err)
		}
	}
	return nil
}
