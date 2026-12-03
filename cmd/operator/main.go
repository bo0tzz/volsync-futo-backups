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

	"github.com/bo0tzz/volsync-futo-backups/internal/controller"
	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
	"github.com/bo0tzz/volsync-futo-backups/internal/naming"
	"github.com/bo0tzz/volsync-futo-backups/internal/track"
)

func main() {
	var metricsAddr, probeAddr string
	var leaderElect bool
	opts := controller.Options{}
	var createHoldOff time.Duration
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metrics endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&leaderElect, "leader-elect", true, "Enable leader election for controller manager.")
	flag.StringVar(&opts.ClusterName, "cluster-name", "", "First part of every endpoint name; unique among the clusters using one FUTO Backups account. Required.")
	flag.StringVar(&opts.PasswordSecret, "password-secret", "volsync-futo-backups-password", "Secret whose password key is the repository password for every repository.")
	flag.StringVar(&opts.APIKeySecret, "api-key-secret", "volsync-futo-backups-api-key", "Secret whose api-key key is the standalone's API key.")
	flag.StringVar(&opts.Service, "service", "futo-backups", "The name of the Service, in the operator's namespace, that the standalone is found through, by its ports named api and restic.")
	flag.StringVar(&opts.APIURL, "api-url", "", "The standalone API's base URL, instead of the one found through --service.")
	flag.StringVar(&opts.ResticURL, "restic-url", "", "RESTIC_REPOSITORY for every Secret, instead of the one found through --service.")
	flag.DurationVar(&opts.ResyncPeriod, "resync-period", 5*time.Minute, "How often each Secret's credential is checked, and the longest wait before retrying a failure.")
	flag.DurationVar(&createHoldOff, "create-hold-off", track.CreateHoldOff, "How long no repository is created after the operator starts, or for an endpoint name after a create whose outcome is unknown. Only lower it in tests.")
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
	if opts.ResyncPeriod <= 0 || createHoldOff <= 0 {
		log.Error(errors.New("must be positive"), "invalid --resync-period or --create-hold-off")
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
		LeaderElectionID:              "volsync-futo-backups.bo0tzz.me",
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
	if err := mgr.AddReadyzCheck("readyz", env.Ready); err != nil {
		log.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	if err := mgr.Start(ctx); err != nil {
		log.Error(err, "manager exited with an error")
		os.Exit(1)
	}
}
