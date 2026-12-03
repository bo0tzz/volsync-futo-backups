package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/futo-org/volsync-futo-backups/internal/decide"
	"github.com/futo-org/volsync-futo-backups/internal/futo"
	"github.com/futo-org/volsync-futo-backups/internal/track"
)

const (
	keyRepository = "RESTIC_REPOSITORY"
	keyUsername   = "RESTIC_REST_USERNAME"
	keySecret     = "RESTIC_REST_PASSWORD"
	keyPassword   = "RESTIC_PASSWORD"

	// recheckAfter is how soon a credential the listener didn't accept is probed again.
	recheckAfter = 20 * time.Second
)

// Event and refusal reasons besides those of package decide.
const (
	reasonConflictingAnnotations = "ConflictingAnnotations"
	reasonSecretNotManaged       = "SecretNotManaged"
	reasonMultipleSources        = "MultipleSources"
	reasonRepositoryGone         = "RepositoryGone"
	reasonPasswordDiffers        = "PasswordDiffers"
	reasonCreatingRepository     = "CreatingRepository"
	reasonRepositoryCreated      = "RepositoryCreated"
	reasonRepositoryAttached     = "RepositoryAttached"
	reasonEndpointRotated        = "EndpointRotated"
	reasonCredentialCopied       = "CredentialCopied"
)

// Reconciler gives a Secret named by opted-in ReplicationSources and ReplicationDestinations a restic
// endpoint.
type Reconciler struct {
	client.Client
	// APIReader reads Secrets the cache doesn't hold.
	APIReader    client.Reader
	Recorder     events.EventRecorder
	Env          *Environment
	Tracker      *track.Tracker
	ClusterName  string
	ResyncPeriod time.Duration

	mu       sync.Mutex
	statuses map[types.NamespacedName]string
}

// refusal is a reconcile that does nothing, for a reason a human may have to look at.
type refusal struct {
	reason, message string
}

func (r *refusal) Error() string {
	return r.reason + ": " + r.message
}

func refuse(reason, format string, args ...any) error {
	return &refusal{reason: reason, message: fmt.Sprintf(format, args...)}
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	g, err := r.group(ctx, req.NamespacedName)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !g.optedIn() {
		r.setStatus(req.NamespacedName, "")
		return ctrl.Result{}, nil
	}

	result, err := r.reconcile(ctx, req.NamespacedName, g)
	var ref *refusal
	if errors.As(err, &ref) {
		refusals.WithLabelValues(ref.reason).Inc()
		r.event(g, corev1.EventTypeWarning, ref.reason, ref.message)
		r.setStatus(req.NamespacedName, ref.reason)
		if err := r.patchStatus(ctx, req.NamespacedName, ref.reason); err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "recording the refusal on the Secret")
		}
	}
	return result, err
}

func (r *Reconciler) reconcile(ctx context.Context, key types.NamespacedName, g *group) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	name, err := g.endpointName(r.ClusterName, key.Namespace, key.Name)
	if err != nil {
		return ctrl.Result{}, refuse(reasonConflictingAnnotations, "Invalid annotations: %v", err)
	}
	pin, err := g.annotation(AnnotationRepositoryID)
	if err != nil {
		return ctrl.Result{}, refuse(reasonConflictingAnnotations, "Invalid annotations: %v", err)
	}
	secret, err := r.secret(ctx, key)
	if err != nil {
		return ctrl.Result{}, err
	}
	e, err := r.Env.Check(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	writers, err := r.writers(ctx, name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(writers) > 1 {
		return ctrl.Result{}, refuse(reasonMultipleSources, "Endpoint %s would be written by %d ReplicationSources: %s", name, len(writers), strings.Join(writers, ", "))
	}

	f := decide.Facts{
		Name:                   name,
		AnnotatedRepository:    pin,
		HasSource:              len(g.sources) > 0,
		Endpoints:              e.endpoints.Endpoints,
		CreateHeldOff:          r.Tracker.CreateHeldOff(name),
		NewRepositoriesHeldOff: r.Tracker.NewRepositoriesHeldOff(),
	}
	if secret != nil {
		f.RecordedRepository = secret.Annotations[AnnotationRepositoryID]
		id, held := secret.Annotations[AnnotationEndpointID], string(secret.Data[keySecret])
		if id != "" && held != "" {
			f.Held = &decide.Credential{EndpointID: id, Secret: held, Wrong: r.Tracker.Wrong(id, held)}
		}
	}
	for _, endpoint := range f.Endpoints {
		if endpoint.Name != name {
			continue
		}
		if f.Shared, err = r.shared(ctx, key, endpoint.ID); err != nil {
			return ctrl.Result{}, err
		}
		f.RotationStopped = r.Tracker.RotationStopped(endpoint.ID)
		f.RotationLimited = r.Tracker.RotationLimited(endpoint.ID)
	}

	action, err := lookup(ctx, e.client, f)
	if err != nil {
		return ctrl.Result{}, err
	}
	log.V(1).Info("decided", "endpoint", name, "action", action.Kind.String())

	endpoint, credential := action.Endpoint, ""
	switch action.Kind {
	case decide.Keep:
		credential = f.Held.Secret
	case decide.Copy:
		credential = action.Secret
		r.event(g, corev1.EventTypeNormal, reasonCredentialCopied, fmt.Sprintf("Copied the credential of endpoint %s from another Secret", name))
	case decide.Rotate:
		c, err := e.client.RotateSecret(ctx, endpoint.ID)
		if err != nil {
			if futo.OutcomeUnknown(err) {
				r.Tracker.RotationUnknown(endpoint.ID)
			}
			if futo.HasStatus(err, http.StatusServiceUnavailable) {
				log.Info("the standalone saved the rotation but couldn't update its listener, so the new secret is lost", "endpoint", name)
			}
			return ctrl.Result{}, fmt.Errorf("rotating endpoint %s: %w", name, err)
		}
		if err := check(c, name, endpoint.RepositoryID); err != nil {
			return ctrl.Result{}, err
		}
		r.Tracker.Rotated(c.Endpoint.ID, c.Secret)
		r.Tracker.Remember(c.Endpoint.ID, c.Secret)
		rotations.Inc()
		log.Info("rotated endpoint", "endpoint", name)
		r.event(g, corev1.EventTypeNormal, reasonEndpointRotated, fmt.Sprintf("Rotated the secret of endpoint %s", name))
		endpoint, credential = c.Endpoint, c.Secret
	case decide.Attach:
		c, err := r.create(ctx, e, name, action.RepositoryID)
		if err != nil {
			return ctrl.Result{}, err
		}
		repositoriesAttached.Inc()
		log.Info("attached repository", "endpoint", name, "repository", action.RepositoryID)
		r.event(g, corev1.EventTypeNormal, reasonRepositoryAttached, fmt.Sprintf("Created endpoint %s for existing repository %s", name, action.RepositoryID))
		endpoint, credential = c.Endpoint, c.Secret
	case decide.Create:
		note := fmt.Sprintf("Creating endpoint %s with a new, empty repository, as none is named %s", name, name)
		if err := r.warnNow(ctx, g, "Create", reasonCreatingRepository, note); err != nil {
			return ctrl.Result{}, err
		}
		repositoriesCreated.Inc()
		c, err := r.create(ctx, e, name, "")
		if err != nil {
			return ctrl.Result{}, err
		}
		log.Info("created repository", "endpoint", name, "repository", c.Endpoint.RepositoryID)
		r.event(g, corev1.EventTypeNormal, reasonRepositoryCreated, fmt.Sprintf("Created endpoint %s with new repository %s", name, c.Endpoint.RepositoryID))
		endpoint, credential = c.Endpoint, c.Secret
	case decide.Refuse:
		return ctrl.Result{}, refuse(action.Refusal.Reason, "%s", action.Refusal.Message)
	default:
		return ctrl.Result{}, fmt.Errorf("unexpected decision %v", action.Kind)
	}

	probe, err := e.listener.Probe(ctx, endpoint.Name, credential)
	if err != nil {
		log.Error(err, "probing the credential", "endpoint", name)
	}
	r.Tracker.Observe(endpoint.ID, credential, probe)
	status := StatusReady
	if probe == futo.ProbeRepositoryGone {
		status = reasonRepositoryGone
		r.event(g, corev1.EventTypeWarning, reasonRepositoryGone, fmt.Sprintf("Repository %s of endpoint %s no longer exists", endpoint.RepositoryID, name))
	}
	if err := r.writeSecret(ctx, key, secret, g, e, endpoint, credential, status); err != nil {
		return ctrl.Result{}, err
	}
	r.Tracker.Delivered(endpoint.ID, credential, key.String())
	r.setStatus(key, status)

	if probe == futo.ProbeRejected || probe == futo.ProbeUnknown {
		return ctrl.Result{RequeueAfter: recheckAfter}, nil
	}
	return ctrl.Result{RequeueAfter: r.ResyncPeriod}, nil
}

// lookup fetches what Decide asks for until it decides.
func lookup(ctx context.Context, c *futo.Client, f decide.Facts) (decide.Action, error) {
	for {
		action := decide.Decide(f)
		var err error
		switch action.Kind {
		case decide.NeedAttachable:
			f.Attachable, err = c.ListAttachableRepositories(ctx)
		case decide.NeedAll:
			f.All, err = c.ListRepositories(ctx)
		case decide.NeedAttachableAfter:
			f.AttachableAfter, err = c.ListAttachableRepositories(ctx)
		case decide.NeedEndpointsAfter:
			var list *futo.Endpoints
			if list, err = c.ListEndpoints(ctx); err == nil {
				f.EndpointsAfter = list.Endpoints
			}
		default:
			return action, nil
		}
		if err != nil {
			return decide.Action{}, fmt.Errorf("looking for the repository of endpoint %s: %w", f.Name, err)
		}
	}
}

// create creates the endpoint, for repositoryID or a new repository, and holds its credential.
func (r *Reconciler) create(ctx context.Context, e *env, name, repositoryID string) (*futo.Credential, error) {
	c, err := e.client.CreateEndpoint(ctx, name, repositoryID)
	if err != nil {
		if futo.OutcomeUnknown(err) {
			r.Tracker.CreateUnknown(name)
		}
		return nil, fmt.Errorf("creating endpoint %s: %w", name, err)
	}
	if err := check(c, name, repositoryID); err != nil {
		return nil, err
	}
	r.Tracker.Remember(c.Endpoint.ID, c.Secret)
	return c, nil
}

// check checks that the standalone answered for the endpoint asked for.
func check(c *futo.Credential, name, repositoryID string) error {
	if c.Endpoint.Name != name || (repositoryID != "" && c.Endpoint.RepositoryID != repositoryID) {
		return fmt.Errorf("asked for endpoint %s on repository %s, got %s on %s", name, repositoryID, c.Endpoint.Name, c.Endpoint.RepositoryID)
	}
	return nil
}

// secret returns the managed Secret, nil if there's none, or a refusal if a Secret exists that isn't managed.
func (r *Reconciler) secret(ctx context.Context, key types.NamespacedName) (*corev1.Secret, error) {
	var secret corev1.Secret
	err := r.Get(ctx, key, &secret)
	if err == nil {
		if secret.Labels[LabelManagedBy] != ManagedBy {
			return nil, refuse(reasonSecretNotManaged, "Secret %s exists without label %s=%s", key.Name, LabelManagedBy, ManagedBy)
		}
		return &secret, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, err
	}
	// Only managed Secrets are cached outside the operator's namespace.
	var meta metav1.PartialObjectMetadata
	meta.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
	switch err := r.APIReader.Get(ctx, key, &meta); {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, err
	case meta.Labels[LabelManagedBy] == ManagedBy:
		return nil, fmt.Errorf("waiting for the cache to have Secret %s", key)
	default:
		return nil, refuse(reasonSecretNotManaged, "Secret %s exists without label %s=%s", key.Name, LabelManagedBy, ManagedBy)
	}
}

// shared returns a credential for the endpoint that isn't known to be wrong, held in memory or by another
// managed Secret, if any.
func (r *Reconciler) shared(ctx context.Context, key types.NamespacedName, endpointID string) (*decide.Credential, error) {
	// The Secret the known credential was written to doesn't get it back: if it no longer holds it, it was
	// deleted or edited, and deleting a Secret is how its credential is replaced.
	if s, holder, ok := r.Tracker.Known(endpointID); ok && holder != key.String() && !r.Tracker.Wrong(endpointID, s) {
		return &decide.Credential{EndpointID: endpointID, Secret: s}, nil
	}
	var list corev1.SecretList
	if err := r.List(ctx, &list, client.MatchingLabels{LabelManagedBy: ManagedBy}); err != nil {
		return nil, err
	}
	for _, s := range list.Items {
		secret := string(s.Data[keySecret])
		if client.ObjectKeyFromObject(&s) == key || s.Annotations[AnnotationEndpointID] != endpointID || secret == "" {
			continue
		}
		if !r.Tracker.Wrong(endpointID, secret) {
			return &decide.Credential{EndpointID: endpointID, Secret: secret}, nil
		}
	}
	return nil, nil
}
