package controller

import (
	"context"
	"fmt"

	volsyncv1alpha1 "github.com/backube/volsync/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/futo-org/volsync-futo-backups/internal/naming"
)

// group is the ReplicationSources and ReplicationDestinations that name one Secret.
type group struct {
	sources      []volsyncv1alpha1.ReplicationSource
	destinations []volsyncv1alpha1.ReplicationDestination
}

func (g *group) objects() []client.Object {
	objects := make([]client.Object, 0, len(g.sources)+len(g.destinations))
	for i := range g.sources {
		objects = append(objects, &g.sources[i])
	}
	for i := range g.destinations {
		objects = append(objects, &g.destinations[i])
	}
	return objects
}

func (g *group) optedIn() bool {
	for _, o := range g.objects() {
		if o.GetAnnotations()[AnnotationEnabled] == "true" {
			return true
		}
	}
	return false
}

// describe names o with its kind.
func describe(o client.Object) string {
	switch o.(type) {
	case *volsyncv1alpha1.ReplicationSource:
		return "ReplicationSource " + o.GetName()
	case *volsyncv1alpha1.ReplicationDestination:
		return "ReplicationDestination " + o.GetName()
	}
	return o.GetName()
}

// annotation returns the value the objects set for key, if any. Objects that set it must agree.
func (g *group) annotation(key string) (string, error) {
	var value, from string
	for _, o := range g.objects() {
		v, ok := o.GetAnnotations()[key]
		if !ok {
			continue
		}
		if from != "" && v != value {
			return "", fmt.Errorf("annotation %s is %q on %s, but %q on %s", key, value, from, v, describe(o))
		}
		value, from = v, describe(o)
	}
	return value, nil
}

// endpointName returns the endpoint name for the Secret in namespace.
func (g *group) endpointName(cluster, namespace, secret string) (string, error) {
	override, err := g.annotation(AnnotationEndpointName)
	if err != nil {
		return "", err
	}
	if override == "" {
		return naming.Endpoint(cluster, namespace, secret), nil
	}
	if err := naming.ValidateEndpoint(override); err != nil {
		return "", fmt.Errorf("annotation %s: %w", AnnotationEndpointName, err)
	}
	return override, nil
}

// group returns the objects in the Secret's namespace that name it.
func (r *Reconciler) group(ctx context.Context, key types.NamespacedName) (*group, error) {
	var g group
	var sources volsyncv1alpha1.ReplicationSourceList
	if err := r.List(ctx, &sources, client.InNamespace(key.Namespace), client.MatchingFields{indexRepository: key.Name}); err != nil {
		return nil, err
	}
	var destinations volsyncv1alpha1.ReplicationDestinationList
	if err := r.List(ctx, &destinations, client.InNamespace(key.Namespace), client.MatchingFields{indexRepository: key.Name}); err != nil {
		return nil, err
	}
	g.sources, g.destinations = sources.Items, destinations.Items
	return &g, nil
}

// allGroups returns every Secret named by a ReplicationSource or ReplicationDestination, with the objects
// naming it.
func (r *Reconciler) allGroups(ctx context.Context) (map[types.NamespacedName]*group, error) {
	groups := map[types.NamespacedName]*group{}
	get := func(namespace, name string) *group {
		key := types.NamespacedName{Namespace: namespace, Name: name}
		if groups[key] == nil {
			groups[key] = &group{}
		}
		return groups[key]
	}
	var sources volsyncv1alpha1.ReplicationSourceList
	if err := r.List(ctx, &sources); err != nil {
		return nil, err
	}
	for _, s := range sources.Items {
		if s.Spec.Restic != nil && s.Spec.Restic.Repository != "" {
			g := get(s.Namespace, s.Spec.Restic.Repository)
			g.sources = append(g.sources, s)
		}
	}
	var destinations volsyncv1alpha1.ReplicationDestinationList
	if err := r.List(ctx, &destinations); err != nil {
		return nil, err
	}
	for _, d := range destinations.Items {
		if d.Spec.Restic != nil && d.Spec.Restic.Repository != "" {
			g := get(d.Namespace, d.Spec.Restic.Repository)
			g.destinations = append(g.destinations, d)
		}
	}
	return groups, nil
}

// writers returns the ReplicationSources, across the cluster, that write to the endpoint name: those naming
// an opted-in Secret whose endpoint name it is, and those naming a managed Secret that holds its credential,
// opted in or not.
func (r *Reconciler) writers(ctx context.Context, name string) ([]string, error) {
	groups, err := r.allGroups(ctx)
	if err != nil {
		return nil, err
	}
	var managed corev1.SecretList
	if err := r.List(ctx, &managed, client.MatchingLabels{LabelManagedBy: ManagedBy}); err != nil {
		return nil, err
	}
	holders := map[types.NamespacedName]bool{}
	for _, s := range managed.Items {
		if s.Annotations[AnnotationEndpointName] == name {
			holders[client.ObjectKeyFromObject(&s)] = true
		}
	}
	var writers []string
	for key, g := range groups {
		if !holders[key] {
			if !g.optedIn() {
				continue
			}
			if n, err := g.endpointName(r.ClusterName, key.Namespace, key.Name); err != nil || n != name {
				continue
			}
		}
		for _, s := range g.sources {
			writers = append(writers, s.Namespace+"/"+s.Name)
		}
	}
	return writers, nil
}
