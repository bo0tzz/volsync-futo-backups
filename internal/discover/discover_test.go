package discover

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func service(ports ...corev1.ServicePort) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "futo-backups", Namespace: "futo"},
		Spec:       corev1.ServiceSpec{Ports: ports},
	}
}

func port(port int32, target intstr.IntOrString, protocol corev1.Protocol) corev1.ServicePort {
	return corev1.ServicePort{Port: port, TargetPort: target, Protocol: protocol}
}

func TestURLs(t *testing.T) {
	tests := []struct {
		name     string
		svc      *corev1.Service
		api      string
		repo     string
		apiError bool
		repoErr  bool
	}{
		{
			name: "ports match the container",
			svc:  service(port(22676, intstr.FromInt32(22676), ""), port(22677, intstr.FromInt32(22677), corev1.ProtocolTCP)),
			api:  "http://futo-backups.futo.svc:22676",
			repo: "rest:http://futo-backups.futo.svc:22677/",
		},
		{
			name: "ports differ from the container",
			svc:  service(port(80, intstr.FromInt32(22676), ""), port(8000, intstr.FromInt32(22677), "")),
			api:  "http://futo-backups.futo.svc:80",
			repo: "rest:http://futo-backups.futo.svc:8000/",
		},
		{
			name: "a port number wins over a targetPort",
			svc:  service(port(22676, intstr.FromInt32(22676), ""), port(22677, intstr.FromInt32(9000), ""), port(81, intstr.FromInt32(22677), "")),
			api:  "http://futo-backups.futo.svc:22676",
			repo: "rest:http://futo-backups.futo.svc:22677/",
		},
		{
			name:     "named targetPorts can't be resolved",
			svc:      service(port(80, intstr.FromString("api"), ""), port(81, intstr.FromString("restic"), "")),
			apiError: true,
			repoErr:  true,
		},
		{
			name:     "UDP doesn't count",
			svc:      service(port(22676, intstr.FromInt32(22676), corev1.ProtocolUDP), port(22677, intstr.FromInt32(22677), corev1.ProtocolUDP)),
			apiError: true,
			repoErr:  true,
		},
		{
			name:     "several targetPorts are ambiguous",
			svc:      service(port(80, intstr.FromInt32(22676), ""), port(81, intstr.FromInt32(22676), ""), port(82, intstr.FromInt32(22677), ""), port(83, intstr.FromInt32(22677), "")),
			apiError: true,
			repoErr:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api, err := APIURL(tt.svc)
			if (err != nil) != tt.apiError || api != tt.api {
				t.Errorf("APIURL() = %q, %v", api, err)
			}
			repo, err := ResticRepository(tt.svc, 22677)
			if (err != nil) != tt.repoErr || repo != tt.repo {
				t.Errorf("ResticRepository() = %q, %v", repo, err)
			}
		})
	}
}
