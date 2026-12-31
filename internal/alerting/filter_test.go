package alerting

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

func alertNamed(name, sev, namespace string) *hearthrackv1beta1.HearthAlert {
	return &hearthrackv1beta1.HearthAlert{
		ObjectMeta: metav1.ObjectMeta{Name: "fa-ab"},
		Spec:       hearthrackv1beta1.HearthAlertSpec{Fingerprint: "ab", AlertName: name, Severity: sev, Namespace: namespace},
	}
}

func TestMatches(t *testing.T) {
	meta := hearthrackv1beta1.AlertFilter{ExcludeAlertNames: []string{"Watchdog", "InfoInhibitor"}}
	cases := []struct {
		name string
		f    hearthrackv1beta1.AlertFilter
		a    *hearthrackv1beta1.HearthAlert
		want bool
	}{
		{"empty filter takes everything", hearthrackv1beta1.AlertFilter{}, alertNamed("Watchdog", "none", ""), true},
		{"excluded name", meta, alertNamed("Watchdog", "none", ""), false},
		{"other name passes", meta, alertNamed("KubeCPUOvercommit", "warning", ""), true},
		{"severity kept", hearthrackv1beta1.AlertFilter{Severities: []string{"critical"}}, alertNamed("X", "critical", ""), true},
		{"severity dropped", hearthrackv1beta1.AlertFilter{Severities: []string{"critical"}}, alertNamed("X", "warning", ""), false},
		{"namespace kept", hearthrackv1beta1.AlertFilter{Namespaces: []string{"acme"}}, alertNamed("X", "warning", "acme"), true},
		{"namespace dropped", hearthrackv1beta1.AlertFilter{Namespaces: []string{"acme"}}, alertNamed("X", "warning", "rook-ceph"), false},
		{"namespace filter drops cluster-wide alerts", hearthrackv1beta1.AlertFilter{Namespaces: []string{"acme"}}, alertNamed("X", "warning", ""), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Matches(tc.f, tc.a); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
