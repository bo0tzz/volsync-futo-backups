// Package discover finds the standalone's API and restic endpoints through the Service that exposes them.
package discover

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
)

// The names of the Service ports that lead to the standalone's API and its restic endpoints.
const (
	APIPortName    = "api"
	ResticPortName = "restic"
)

// APIURL returns the API's base URL through the Service.
func APIURL(svc *corev1.Service) (string, error) {
	port, err := servicePort(svc, APIPortName)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("http://%s:%d", host(svc), port), nil
}

// ResticRepository returns the RESTIC_REPOSITORY value that reaches the restic endpoints through the Service.
func ResticRepository(svc *corev1.Service) (string, error) {
	port, err := servicePort(svc, ResticPortName)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("rest:http://%s:%d/", host(svc), port), nil
}

// host is the Service's name as movers in other namespaces resolve it.
func host(svc *corev1.Service) string {
	return svc.Name + "." + svc.Namespace + ".svc"
}

func servicePort(svc *corev1.Service, name string) (int32, error) {
	for _, p := range svc.Spec.Ports {
		if p.Name == name && (p.Protocol == "" || p.Protocol == corev1.ProtocolTCP) {
			return p.Port, nil
		}
	}
	return 0, fmt.Errorf("no TCP port named %s in Service %s/%s", name, svc.Namespace, svc.Name)
}
