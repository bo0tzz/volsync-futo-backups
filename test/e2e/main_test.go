//go:build e2e

// Package e2e tests the operator as the chart installs it, against upstream VolSync and FUTO's real standalone
// and cloud services in the kind cluster from `mise run e2e:up`.
package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	volsyncv1alpha1 "github.com/backube/volsync/api/v1alpha1"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// kubeContext is the only context the tests use.
	kubeContext       = "kind-volsync-futo-backups-e2e"
	operatorNamespace = "volsync-futo-backups"
	operatorName      = "volsync-futo-backups"
	clusterName       = "e2e"
	resticPassword    = "e2e restic password"
	apiKeySecret      = "volsync-futo-backups-api-key"
	resticRepository  = "rest:http://futo-backups.volsync-futo-backups.svc:22677/"
	// The standalone and its database, as example/ names them.
	standaloneName     = "futo-backups"
	standaloneVolume   = "futo-backups-data"
	standaloneDatabase = "cnpg.io/cluster=futo-backups-db"
)

var (
	cfg       *rest.Config
	k8s       client.Client
	clientset *kubernetes.Clientset
)

// Tests that change what every test shares, such as the operator, FUTO's API or the standalone, don't call
// t.Parallel, so they run before the parallel ones start.
func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ctrl.SetLogger(logr.Discard())
	// Only the kubeconfig e2e:up writes is read, never KUBECONFIG, ~/.kube/config or in-cluster config.
	kubeconfig, err := clientcmd.LoadFromFile(filepath.Join("..", "..", ".e2e", "kubeconfig"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "loading the e2e cluster's kubeconfig: %v\n", err)
		return 1
	}
	if cfg, err = clientcmd.NewNonInteractiveClientConfig(*kubeconfig, kubeContext, &clientcmd.ConfigOverrides{}, nil).ClientConfig(); err != nil {
		fmt.Fprintf(os.Stderr, "loading the %s context: %v\n", kubeContext, err)
		return 1
	}
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(volsyncv1alpha1.AddToScheme(scheme))
	if k8s, err = client.New(cfg, client.Options{Scheme: scheme}); err != nil {
		fmt.Fprintf(os.Stderr, "creating client: %v\n", err)
		return 1
	}
	if clientset, err = kubernetes.NewForConfig(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "creating clientset: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := connect(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "connecting the standalone: %v\n", err)
		return 1
	}
	if err := operatorReady(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "waiting for the operator: %v\n", err)
		return 1
	}
	return m.Run()
}
