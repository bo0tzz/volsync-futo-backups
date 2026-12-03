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

func port(name string, port int32, protocol corev1.Protocol) corev1.ServicePort {
	return corev1.ServicePort{Name: name, Port: port, Protocol: protocol}
}

func targeted(name string, port int32, target intstr.IntOrString) corev1.ServicePort {
	return corev1.ServicePort{Name: name, Port: port, TargetPort: target}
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
			name: "named ports",
			svc:  service(port("api", 22676, ""), port("restic", 22677, corev1.ProtocolTCP)),
			api:  "http://futo-backups.futo.svc:22676",
			repo: "rest:http://futo-backups.futo.svc:22677/",
		},
		{
			name: "other port numbers",
			svc:  service(port("api", 80, ""), port("restic", 8000, "")),
			api:  "http://futo-backups.futo.svc:80",
			repo: "rest:http://futo-backups.futo.svc:8000/",
		},
		{
			name: "target ports don't matter",
			svc:  service(targeted("api", 80, intstr.FromString("http")), targeted("restic", 8000, intstr.FromInt32(9000))),
			api:  "http://futo-backups.futo.svc:80",
			repo: "rest:http://futo-backups.futo.svc:8000/",
		},
		{
			name:     "port numbers alone don't count",
			svc:      service(port("http", 22676, ""), port("rest", 22677, "")),
			apiError: true,
			repoErr:  true,
		},
		{
			name:     "target ports alone don't count",
			svc:      service(targeted("http", 80, intstr.FromString("api")), targeted("rest", 81, intstr.FromString("restic"))),
			apiError: true,
			repoErr:  true,
		},
		{
			name:     "UDP doesn't count",
			svc:      service(port("api", 22676, corev1.ProtocolUDP), port("restic", 22677, corev1.ProtocolUDP)),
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
			repo, err := ResticRepository(tt.svc)
			if (err != nil) != tt.repoErr || repo != tt.repo {
				t.Errorf("ResticRepository() = %q, %v", repo, err)
			}
		})
	}
}
