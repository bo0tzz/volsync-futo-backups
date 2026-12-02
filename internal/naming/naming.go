// Package naming derives restic endpoint names from Kubernetes identities.
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

const (
	maxLength  = 63
	hashLength = 10
)

var (
	endpointPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	clusterPattern  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
)

// ValidateCluster returns an error if name can't be a cluster name.
func ValidateCluster(name string) error {
	if !clusterPattern.MatchString(name) {
		return fmt.Errorf("must be 1-32 lowercase letters, digits or dashes, starting and ending with a letter or digit")
	}
	return nil
}

// ValidateEndpoint returns an error if name can't be a restic endpoint name.
func ValidateEndpoint(name string) error {
	if !endpointPattern.MatchString(name) {
		return fmt.Errorf("must be 1-63 lowercase letters, digits, dashes or underscores, starting with a letter or digit")
	}
	return nil
}

// Endpoint returns the endpoint name of the Secret namespace/secret in cluster.
//
// Kubernetes names and cluster names can't contain "_", so names joined with a single "_" never collide.
// A name that has to be changed to fit gets "__" and a hash of the original instead, which no unchanged name
// contains.
func Endpoint(cluster, namespace, secret string) string {
	name := cluster + "_" + namespace + "_" + secret
	if len(name) <= maxLength && !strings.Contains(name, ".") {
		return name
	}

	sum := sha256.Sum256([]byte(cluster + "/" + namespace + "/" + secret))
	suffix := "__" + hex.EncodeToString(sum[:])[:hashLength]
	name = strings.ReplaceAll(name, ".", "-")
	return name[:min(len(name), maxLength-len(suffix))] + suffix
}
