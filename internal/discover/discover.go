// Package discover finds the standalone's API and restic endpoint listener through the Service that exposes
// it.
package discover

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// APIPort is the port the standalone's API listens on.
const APIPort = 22676

// APIURL returns the API's base URL through the Service.
func APIURL(svc *corev1.Service) (string, error) {
	port, err := servicePort(svc, APIPort)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("http://%s:%d", host(svc), port), nil
}

// ResticRepository returns the RESTIC_REPOSITORY value that reaches the listener, which listens on
// listenerPort inside the standalone, through the Service.
func ResticRepository(svc *corev1.Service, listenerPort int) (string, error) {
	port, err := servicePort(svc, listenerPort)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("rest:http://%s:%d/", host(svc), port), nil
}

// host is the Service's name as movers in other namespaces resolve it.
func host(svc *corev1.Service) string {
	return svc.Name + "." + svc.Namespace + ".svc"
}

// servicePort returns the Service port that leads to want in the standalone: a port that is want, or else
// the only port whose numeric targetPort is want. Named targetPorts can't be resolved without the pods.
func servicePort(svc *corev1.Service, want int) (int32, error) {
	var targets []int32
	for _, p := range svc.Spec.Ports {
		if p.Protocol != "" && p.Protocol != corev1.ProtocolTCP {
			continue
		}
		if int(p.Port) == want {
			return p.Port, nil
		}
		if p.TargetPort.Type == intstr.Int && int(p.TargetPort.IntVal) == want {
			targets = append(targets, p.Port)
		}
	}
	switch len(targets) {
	case 0:
		return 0, fmt.Errorf("service %s/%s has no TCP port %d or port with targetPort %d", svc.Namespace, svc.Name, want, want)
	case 1:
		return targets[0], nil
	default:
		return 0, fmt.Errorf("service %s/%s has several ports with targetPort %d", svc.Namespace, svc.Name, want)
	}
}
