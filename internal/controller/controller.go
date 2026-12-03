// Package controller gives the restic Secrets of opted-in ReplicationSources and ReplicationDestinations a
// restic endpoint on the FUTO Backups standalone container.
package controller

import (
	"context"
	"net/http"
	"time"

	volsyncv1alpha1 "github.com/backube/volsync/api/v1alpha1"
	"golang.org/x/time/rate"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/bo0tzz/volsync-futo-backups/internal/track"
)

const (
	prefix = "volsync-futo-backups.bo0tzz.me/"

	// AnnotationEnabled opts a ReplicationSource or ReplicationDestination in.
	AnnotationEnabled = prefix + "enabled"
	// AnnotationEndpointName overrides the endpoint name, on the objects naming a Secret, and records it on
	// the Secret.
	AnnotationEndpointName = prefix + "endpoint-name"
	// AnnotationRepositoryID pins the repository, on the objects naming a Secret, and records it on the
	// Secret.
	AnnotationRepositoryID = prefix + "repository-id"
	// AnnotationEndpointID records the endpoint's ID on the Secret.
	AnnotationEndpointID = prefix + "endpoint-id"
	// AnnotationStatus is the Secret's status: Ready, or why it isn't.
	AnnotationStatus = prefix + "status"

	LabelManagedBy = "app.kubernetes.io/managed-by"
	ManagedBy      = "volsync-futo-backups"

	StatusReady = "Ready"

	indexRepository = "spec.restic.repository"
)

// Leader election:
// +kubebuilder:rbac:groups=coordination.k8s.io,namespace=volsync-futo-backups,resources=leases,verbs=get;create;update
// +kubebuilder:rbac:groups="",namespace=volsync-futo-backups,resources=events,verbs=create;patch
// The standalone's Service:
// +kubebuilder:rbac:groups="",namespace=volsync-futo-backups,resources=services,verbs=get;list;watch
// +kubebuilder:rbac:groups=volsync.backube,resources=replicationsources;replicationdestinations,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Options configures the controller.
type Options struct {
	// Namespace is the operator's own namespace, where its configuration and the standalone's Service are.
	Namespace   string
	ClusterName string
	// PasswordSecret and APIKeySecret name Secrets in Namespace.
	PasswordSecret string
	APIKeySecret   string
	// Service names the standalone's Service in Namespace.
	Service string
	// APIURL and ResticURL override what's found through Service.
	APIURL    string
	ResticURL string
	// ResyncPeriod is how often each Secret's credential is checked.
	ResyncPeriod time.Duration
	HTTP         *http.Client
	Tracker      *track.Tracker
}

// Setup registers the controller with the manager and returns the check of its environment, for readiness.
func Setup(ctx context.Context, mgr ctrl.Manager, opts Options) (*Environment, error) {
	indexer := mgr.GetFieldIndexer()
	if err := indexer.IndexField(ctx, &volsyncv1alpha1.ReplicationSource{}, indexRepository, func(o client.Object) []string {
		if restic := o.(*volsyncv1alpha1.ReplicationSource).Spec.Restic; restic != nil && restic.Repository != "" {
			return []string{restic.Repository}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := indexer.IndexField(ctx, &volsyncv1alpha1.ReplicationDestination{}, indexRepository, func(o client.Object) []string {
		if restic := o.(*volsyncv1alpha1.ReplicationDestination).Spec.Restic; restic != nil && restic.Repository != "" {
			return []string{restic.Repository}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	env := &Environment{
		Reader:         mgr.GetClient(),
		Namespace:      opts.Namespace,
		PasswordSecret: opts.PasswordSecret,
		APIKeySecret:   opts.APIKeySecret,
		Service:        opts.Service,
		APIURL:         opts.APIURL,
		ResticURL:      opts.ResticURL,
		HTTP:           opts.HTTP,
	}
	r := &Reconciler{
		Client:       mgr.GetClient(),
		APIReader:    mgr.GetAPIReader(),
		Recorder:     mgr.GetEventRecorder(ManagedBy),
		Env:          env,
		Tracker:      opts.Tracker,
		ClusterName:  opts.ClusterName,
		ResyncPeriod: opts.ResyncPeriod,
		statuses:     map[types.NamespacedName]string{},
	}
	return env, ctrl.NewControllerManagedBy(mgr).
		Named("secret").
		Watches(&volsyncv1alpha1.ReplicationSource{}, handler.EnqueueRequestsFromMapFunc(repositorySecret)).
		Watches(&volsyncv1alpha1.ReplicationDestination{}, handler.EnqueueRequestsFromMapFunc(repositorySecret)).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.secretRequests)).
		Watches(&corev1.Service{}, handler.EnqueueRequestsFromMapFunc(r.serviceRequests)).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1, RateLimiter: rateLimiter(opts.ResyncPeriod)}).
		Complete(r)
}

// rateLimiter is controller-runtime's default, but retries a failing Secret at least once a resync period
// rather than backing off to 16 minutes, so Secrets recover soon after the standalone or FUTO Backups does.
func rateLimiter(resync time.Duration) workqueue.TypedRateLimiter[reconcile.Request] {
	return workqueue.NewTypedMaxOfRateLimiter(
		workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](5*time.Millisecond, resync),
		&workqueue.TypedBucketRateLimiter[reconcile.Request]{Limiter: rate.NewLimiter(rate.Limit(10), 100)},
	)
}

// CacheOptions caches managed Secrets, and the Secrets and Services in the operator's namespace.
func CacheOptions(namespace string) cache.Options {
	return cache.Options{
		ByObject: map[client.Object]cache.ByObject{
			&corev1.Secret{}: {Namespaces: map[string]cache.Config{
				namespace:           {},
				cache.AllNamespaces: {LabelSelector: labels.SelectorFromSet(labels.Set{LabelManagedBy: ManagedBy})},
			}},
			&corev1.Service{}: {Namespaces: map[string]cache.Config{namespace: {}}},
		},
	}
}

// repositorySecret maps a ReplicationSource or ReplicationDestination to the Secret it names.
func repositorySecret(_ context.Context, o client.Object) []reconcile.Request {
	var repository string
	switch o := o.(type) {
	case *volsyncv1alpha1.ReplicationSource:
		if o.Spec.Restic != nil {
			repository = o.Spec.Restic.Repository
		}
	case *volsyncv1alpha1.ReplicationDestination:
		if o.Spec.Restic != nil {
			repository = o.Spec.Restic.Repository
		}
	}
	if repository == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: o.GetNamespace(), Name: repository}}}
}

// secretRequests maps a managed Secret to itself, and the operator's configuration to every Secret.
func (r *Reconciler) secretRequests(ctx context.Context, o client.Object) []reconcile.Request {
	if o.GetNamespace() == r.Env.Namespace && (o.GetName() == r.Env.PasswordSecret || o.GetName() == r.Env.APIKeySecret) {
		return r.allSecrets(ctx)
	}
	if o.GetLabels()[LabelManagedBy] == ManagedBy {
		return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(o)}}
	}
	return nil
}

func (r *Reconciler) serviceRequests(ctx context.Context, o client.Object) []reconcile.Request {
	if o.GetNamespace() == r.Env.Namespace && o.GetName() == r.Env.Service {
		return r.allSecrets(ctx)
	}
	return nil
}

// allSecrets returns every Secret an opted-in object names.
func (r *Reconciler) allSecrets(ctx context.Context) []reconcile.Request {
	groups, err := r.allGroups(ctx)
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "listing replication objects")
		return nil
	}
	var requests []reconcile.Request
	for key, g := range groups {
		if g.optedIn() {
			requests = append(requests, reconcile.Request{NamespacedName: key})
		}
	}
	return requests
}
