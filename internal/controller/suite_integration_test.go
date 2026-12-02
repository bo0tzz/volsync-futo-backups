//go:build integration

package controller_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	volsyncv1alpha1 "github.com/backube/volsync/api/v1alpha1"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/bo0tzz/volsync-futo-backups/internal/controller"
	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
	"github.com/bo0tzz/volsync-futo-backups/internal/futo/futotest"
	"github.com/bo0tzz/volsync-futo-backups/internal/track"
)

const (
	operatorNamespace = "volsync-futo-backups"
	apiKey            = "fbk_test"
	password          = "correct horse battery staple"
	cluster           = "test"
	passwordSecret    = "password"
	apiKeySecret      = "api-key"
	holdOff           = time.Minute
)

var (
	k8s        client.Client
	standalone *futotest.Server
	clock      = &testClock{t: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}
	listener   *futo.Listener
)

// testClock is the tracker's clock, which tests move forward to skip waits.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	if os.Getenv("TEST_LOG") != "" {
		ctrl.SetLogger(zap.New(zap.WriteTo(os.Stderr), zap.UseDevMode(true)))
	} else {
		ctrl.SetLogger(logr.Discard())
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("testdata", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "starting envtest: %v\n", err)
		return 1
	}
	defer func() {
		if err := env.Stop(); err != nil {
			fmt.Fprintf(os.Stderr, "stopping envtest: %v\n", err)
		}
	}()

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(volsyncv1alpha1.AddToScheme(scheme))
	k8s, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating client: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, o := range []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: operatorNamespace}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: passwordSecret, Namespace: operatorNamespace}, StringData: map[string]string{"password": password}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: apiKeySecret, Namespace: operatorNamespace}, StringData: map[string]string{"api-key": apiKey + "\n"}},
	} {
		if err := k8s.Create(ctx, o); err != nil {
			fmt.Fprintf(os.Stderr, "creating %s: %v\n", o.GetName(), err)
			return 1
		}
	}

	standalone = futotest.NewServer(apiKey)
	defer standalone.Close()
	if listener, err = futo.ListenerFromRepository(standalone.ResticRepository(), nil); err != nil {
		fmt.Fprintf(os.Stderr, "listener: %v\n", err)
		return 1
	}
	tracker := track.New(clock.now, holdOff)
	clock.advance(holdOff)

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:  scheme,
		Cache:   controller.CacheOptions(operatorNamespace),
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating manager: %v\n", err)
		return 1
	}
	if _, err := controller.Setup(ctx, mgr, controller.Options{
		Namespace:      operatorNamespace,
		ClusterName:    cluster,
		PasswordSecret: passwordSecret,
		APIKeySecret:   apiKeySecret,
		Service:        "futo-backups",
		APIURL:         standalone.API.URL,
		ResticURL:      standalone.ResticRepository(),
		ResyncPeriod:   time.Hour,
		HTTP:           &http.Client{Timeout: 5 * time.Second},
		Tracker:        tracker,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "setting up the controller: %v\n", err)
		return 1
	}
	go func() {
		if err := mgr.Start(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "manager: %v\n", err)
		}
	}()
	if !mgr.GetCache().WaitForCacheSync(ctx) {
		fmt.Fprintln(os.Stderr, "cache didn't sync")
		return 1
	}
	return m.Run()
}

var namespaces atomic.Int32

// newNamespace creates a namespace for one test.
func newNamespace(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf("t%d", namespaces.Add(1))
	create(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
	return name
}

func create(t *testing.T, o client.Object) {
	t.Helper()
	if err := k8s.Create(context.Background(), o); err != nil {
		t.Fatalf("creating %s: %v", o.GetName(), err)
	}
}

func optIn(extra map[string]string) map[string]string {
	annotations := map[string]string{controller.AnnotationEnabled: "true"}
	for k, v := range extra {
		annotations[k] = v
	}
	return annotations
}

func source(namespace, name, repository string, annotations map[string]string) *volsyncv1alpha1.ReplicationSource {
	return &volsyncv1alpha1.ReplicationSource{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Annotations: annotations},
		Spec: volsyncv1alpha1.ReplicationSourceSpec{
			SourcePVC: name,
			Restic:    &volsyncv1alpha1.ReplicationSourceResticSpec{Repository: repository},
		},
	}
}

func destination(namespace, name, repository string, annotations map[string]string) *volsyncv1alpha1.ReplicationDestination {
	return &volsyncv1alpha1.ReplicationDestination{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Annotations: annotations},
		Spec: volsyncv1alpha1.ReplicationDestinationSpec{
			Restic: &volsyncv1alpha1.ReplicationDestinationResticSpec{Repository: repository},
		},
	}
}

// eventually polls check until it succeeds, or fails the test with its last error.
func eventually(t *testing.T, check func() error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// consistently fails the test if check fails within a few seconds.
func consistently(t *testing.T, check func() error) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := check(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func getSecret(namespace, name string) (*corev1.Secret, error) {
	var secret corev1.Secret
	err := k8s.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: name}, &secret)
	return &secret, err
}

// ready waits until the Secret is Ready and its credential works, and returns it.
func ready(t *testing.T, namespace, name string) *corev1.Secret {
	t.Helper()
	var secret *corev1.Secret
	eventually(t, func() error {
		var err error
		if secret, err = getSecret(namespace, name); err != nil {
			return err
		}
		if status := secret.Annotations[controller.AnnotationStatus]; status != controller.StatusReady {
			return fmt.Errorf("status %q", status)
		}
		return works(secret)
	})
	return secret
}

// works checks that the Secret's credential gets through the listener.
func works(secret *corev1.Secret) error {
	probe, err := listener.Probe(context.Background(), string(secret.Data["RESTIC_REST_USERNAME"]), string(secret.Data["RESTIC_REST_PASSWORD"]))
	if probe != futo.ProbeWorks && probe != futo.ProbeUninitialized {
		return fmt.Errorf("probe: %v %v", probe, err)
	}
	return nil
}

// hasEvent checks that an object in the namespace got an event with reason.
func hasEvent(namespace, object, reason string) error {
	var list eventsv1.EventList
	if err := k8s.List(context.Background(), &list, client.InNamespace(namespace)); err != nil {
		return err
	}
	for _, e := range list.Items {
		if e.Regarding.Name == object && e.Reason == reason {
			return nil
		}
	}
	return fmt.Errorf("no %s event on %s", reason, object)
}

func endpoint(name string) *futotest.Endpoint {
	for _, e := range standalone.Endpoints() {
		if e.Name == name {
			return &e
		}
	}
	return nil
}

// touch changes an annotation on the object to make the operator reconcile its Secret.
func touch(t *testing.T, o client.Object) {
	t.Helper()
	ctx := context.Background()
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(o), o); err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(o.DeepCopyObject().(client.Object))
	annotations := o.GetAnnotations()
	annotations["touched"] = time.Now().String()
	o.SetAnnotations(annotations)
	if err := k8s.Patch(ctx, o, patch); err != nil {
		t.Fatal(err)
	}
}
