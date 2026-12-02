package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestEndpoint(t *testing.T) {
	tests := []struct {
		name                       string
		cluster, namespace, secret string
		want                       string
	}{
		{name: "plain", cluster: "clusterfuck", namespace: "immich", secret: "immich-restic", want: "clusterfuck_immich_immich-restic"},
		{name: "dot", cluster: "c", namespace: "ns", secret: "a.b", want: "c_ns_a-b__" + hashOf("c", "ns", "a.b")},
		{
			name:      "too long",
			cluster:   "clusterfuck",
			namespace: "a-very-long-namespace-name",
			secret:    "with-an-equally-long-secret-name",
			want:      "clusterfuck_a-very-long-namespace-name_with-an-equa__" + hashOf("clusterfuck", "a-very-long-namespace-name", "with-an-equally-long-secret-name"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Endpoint(tt.cluster, tt.namespace, tt.secret)
			if got != tt.want {
				t.Errorf("Endpoint() = %q, want %q", got, tt.want)
			}
			if err := ValidateEndpoint(got); err != nil {
				t.Errorf("Endpoint() = %q: %v", got, err)
			}
		})
	}
}

func TestEndpointInjective(t *testing.T) {
	pairs := [][2][3]string{
		{{"c", "media", "foo-bar"}, {"c", "media-foo", "bar"}},
		{{"c", "ns", "a.b"}, {"c", "ns", "a-b"}},
		{{"c", "ns", strings.Repeat("a", 60)}, {"c", "ns", strings.Repeat("a", 61)}},
		{{"c-a", "b", "s"}, {"c", "a-b", "s"}},
	}
	for _, pair := range pairs {
		a := Endpoint(pair[0][0], pair[0][1], pair[0][2])
		b := Endpoint(pair[1][0], pair[1][1], pair[1][2])
		if a == b {
			t.Errorf("%v and %v both map to %q", pair[0], pair[1], a)
		}
	}
}

func TestEndpointChangedNamesAreMarked(t *testing.T) {
	unchanged := Endpoint("c", "ns", "secret")
	if strings.Contains(unchanged, "__") {
		t.Errorf("unchanged name %q contains __", unchanged)
	}
	changed := Endpoint("c", strings.Repeat("n", 63), "secret")
	if !strings.Contains(changed, "__") {
		t.Errorf("changed name %q lacks __", changed)
	}
	if len(changed) != maxLength {
		t.Errorf("changed name %q is %d long, want %d", changed, len(changed), maxLength)
	}
}

func TestValidateCluster(t *testing.T) {
	valid := []string{"a", "clusterfuck", "k8s-prod-1", strings.Repeat("a", 32)}
	invalid := []string{"", "Upper", "under_score", "-lead", "trail-", "dot.ted", strings.Repeat("a", 33)}
	for _, name := range valid {
		if err := ValidateCluster(name); err != nil {
			t.Errorf("ValidateCluster(%q) = %v", name, err)
		}
	}
	for _, name := range invalid {
		if err := ValidateCluster(name); err == nil {
			t.Errorf("ValidateCluster(%q) = nil", name)
		}
	}
}

func hashOf(cluster, namespace, secret string) string {
	sum := sha256.Sum256([]byte(cluster + "/" + namespace + "/" + secret))
	return hex.EncodeToString(sum[:])[:10]
}
