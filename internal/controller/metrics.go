package controller

import (
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	repositoriesCreated = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "volsync_futo_backups_repositories_created_total",
		Help: "Endpoints created with a new repository, counted when the create is sent.",
	})
	repositoriesAttached = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "volsync_futo_backups_repositories_attached_total",
		Help: "Endpoints created for an existing repository.",
	})
	rotations = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "volsync_futo_backups_rotations_total",
		Help: "Endpoint secrets rotated.",
	})
	refusals = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "volsync_futo_backups_refusals_total",
		Help: "Reconciles refused, by reason.",
	}, []string{"reason"})
	secrets = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "volsync_futo_backups_secrets",
		Help: "Managed Secrets, by status.",
	}, []string{"status"})
)

func init() {
	metrics.Registry.MustRegister(repositoriesCreated, repositoriesAttached, rotations, refusals, secrets)
}

// setStatus records a Secret's status for the gauge, or forgets it if status is empty.
func (r *Reconciler) setStatus(key types.NamespacedName, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if status == "" {
		delete(r.statuses, key)
	} else {
		r.statuses[key] = status
	}
	counts := map[string]float64{}
	for _, s := range r.statuses {
		counts[s]++
	}
	secrets.Reset()
	for s, n := range counts {
		secrets.WithLabelValues(s).Set(n)
	}
}
