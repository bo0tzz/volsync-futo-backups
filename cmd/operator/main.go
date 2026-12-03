package main

import (
	"errors"
	"flag"
	"net/http"
	"os"
	"time"

	volsyncv1alpha1 "github.com/backube/volsync/api/v1alpha1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/futo-org/volsync-futo-backups/internal/controller"
	"github.com/futo-org/volsync-futo-backups/internal/futo"
	"github.com/futo-org/volsync-futo-backups/internal/naming"
	"github.com/futo-org/volsync-futo-backups/internal/track"
)

func main() {
	var metricsAddr, probeAddr string
	var leaderElect bool
	opts := controller.Options{}
	var createHoldOff time.Duration
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metrics endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&leaderElect, "leader-elect", true, "Enable leader election for controller manager.")
	flag.StringVar(&opts.ClusterName, "cluster-name", "", "The cluster's name, which starts every endpoint name. It must be unique among the clusters that use one FUTO Backups account, and stay the same when the cluster is rebuilt. Required.")
	flag.StringVar(&opts.PasswordSecret, "password-secret", "volsync-futo-backups-password", "The name of the Secret, in the operator's namespace, whose password key holds the restic password of every repository.")
	flag.StringVar(&opts.APIKeySecret, "api-key-secret", "volsync-futo-backups-api-key", "The name of the Secret, in the operator's namespace, whose api-key key holds the standalone's API key.")
	flag.StringVar(&opts.Service, "service", "futo-backups", "The name of the Service, in the operator's namespace, that the standalone is found through, by its ports named api and restic.")
	flag.StringVar(&opts.APIURL, "api-url", "", "The base URL of the standalone's API. Overrides the one found through --service.")
	flag.StringVar(&opts.ResticURL, "restic-url", "", "The RESTIC_REPOSITORY that reaches the standalone's restic endpoints, written to every Secret. Overrides the one found through --service.")
	flag.DurationVar(&opts.ResyncPeriod, "resync-period", 5*time.Minute, "The period at which each Secret's credential is checked. It is also the longest backoff before a failed Secret is retried.")
	flag.DurationVar(&createHoldOff, "create-hold-off", track.CreateHoldOff, "The duration after startup during which no repository is created, and after a create whose outcome is unknown during which none is created with that endpoint name. Lower it only in tests.")
	logOpts := zap.Options{}
	logOpts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&logOpts)))
	log := ctrl.Log.WithName("setup")

	if err := naming.ValidateCluster(opts.ClusterName); err != nil {
		log.Error(err, "invalid --cluster-name")
		os.Exit(1)
	}
	if opts.ResticURL != "" {
		if _, err := futo.ListenerFromRepository(opts.ResticURL, nil); err != nil {
			log.Error(err, "invalid --restic-url")
			os.Exit(1)
		}
	}
	if opts.ResyncPeriod <= 0 {
		log.Error(errors.New("must be positive"), "invalid --resync-period")
		os.Exit(1)
	}
	if createHoldOff <= 0 {
		log.Error(errors.New("must be positive"), "invalid --create-hold-off")
		os.Exit(1)
	}
	opts.Namespace = os.Getenv("RUNTIME_NAMESPACE")
	if opts.Namespace == "" {
		log.Error(nil, "RUNTIME_NAMESPACE must be set to the namespace the operator runs in")
		os.Exit(1)
	}
	opts.HTTP = &http.Client{Timeout: 30 * time.Second}
	opts.Tracker = track.New(nil, createHoldOff)
	ctx := ctrl.SetupSignalHandler()

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(volsyncv1alpha1.AddToScheme(scheme))

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                        scheme,
		Cache:                         controller.CacheOptions(opts.Namespace),
		Metrics:                       metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress:        probeAddr,
		LeaderElection:                leaderElect,
		LeaderElectionID:              "volsync.backups.futo.tech",
		LeaderElectionNamespace:       opts.Namespace,
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		log.Error(err, "unable to create manager")
		os.Exit(1)
	}

	env, err := controller.Setup(ctx, mgr, opts)
	if err != nil {
		log.Error(err, "unable to set up the controller")
		os.Exit(1)
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		log.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.Add(env); err != nil {
		log.Error(err, "unable to set up the environment check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", env.Ready); err != nil {
		log.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	if err := mgr.Start(ctx); err != nil {
		log.Error(err, "manager exited with an error")
		os.Exit(1)
	}
}
