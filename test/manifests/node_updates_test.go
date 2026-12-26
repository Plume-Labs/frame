package manifests

import (
	"path/filepath"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/yaml"
)

// node-updates reads host state and must stay what its spec promises: not
// privileged, no host namespace, no Kubernetes token, no egress, read-only
// everywhere (docs/specs/2026-12-26-mises-a-jour-des-noeuds.md). A later edit
// that widens any of these fails here before a reviewer has to notice it.
func TestNodeUpdatesStaysUnprivilegedAndReadOnly(t *testing.T) {
	dir := filepath.Join(Root(t), "deploy/kubernetes/base/node-updates")
	var ds appsv1.DaemonSet
	if err := yaml.Unmarshal(docs(t, filepath.Join(dir, "daemonset.yaml"))[0], &ds); err != nil {
		t.Fatal(err)
	}
	spec := ds.Spec.Template.Spec
	checkPod(t, spec)
	if len(spec.Containers) != 1 || len(spec.InitContainers) != 0 {
		t.Fatalf("one container expected, got %d (+%d init)", len(spec.Containers), len(spec.InitContainers))
	}
	checkContainer(t, spec.Containers[0].SecurityContext)
	checkHostMounts(t, spec)

	var np networkingv1.NetworkPolicy
	if err := yaml.Unmarshal(docs(t, filepath.Join(dir, "networkpolicy.yaml"))[0], &np); err != nil {
		t.Fatal(err)
	}
	egress := false
	for _, p := range np.Spec.PolicyTypes {
		egress = egress || p == networkingv1.PolicyTypeEgress
	}
	if !egress || len(np.Spec.Egress) != 0 {
		t.Error("egress is not denied")
	}
	for k, v := range np.Spec.PodSelector.MatchLabels {
		if ds.Spec.Template.Labels[k] != v {
			t.Errorf("the NetworkPolicy does not select the DaemonSet's pods (%s=%s)", k, v)
		}
	}
}

func checkPod(t *testing.T, spec corev1.PodSpec) {
	t.Helper()
	if spec.HostPID || spec.HostNetwork || spec.HostIPC {
		t.Error("a host namespace is shared")
	}
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
		t.Error("the pod mounts a Kubernetes token")
	}
	if spec.SecurityContext == nil || spec.SecurityContext.RunAsNonRoot == nil || !*spec.SecurityContext.RunAsNonRoot {
		t.Error("the pod may run as root")
	}
}

func checkContainer(t *testing.T, sc *corev1.SecurityContext) {
	t.Helper()
	switch {
	case sc == nil:
		t.Fatal("no container securityContext")
	case sc.Privileged != nil && *sc.Privileged:
		t.Error("privileged")
	case sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation:
		t.Error("privilege escalation allowed")
	case sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem:
		t.Error("root filesystem writable")
	case sc.Capabilities == nil || len(sc.Capabilities.Add) > 0 ||
		len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL":
		t.Error("capabilities not all dropped")
	}
}

func checkHostMounts(t *testing.T, spec corev1.PodSpec) {
	t.Helper()
	hostPaths := map[string]bool{}
	for _, v := range spec.Volumes {
		if v.HostPath != nil {
			hostPaths[v.Name] = true
		}
	}
	if len(hostPaths) == 0 {
		t.Error("no host mount found: the test no longer reads the DaemonSet")
	}
	for _, m := range spec.Containers[0].VolumeMounts {
		rro := m.RecursiveReadOnly != nil && *m.RecursiveReadOnly == corev1.RecursiveReadOnlyEnabled
		plain := m.ReadOnly && rro && m.MountPropagation == nil
		if hostPaths[m.Name] && (!plain || !strings.HasPrefix(m.MountPath, "/host/")) {
			t.Errorf("host mount %s is not a plain, recursively read-only mount under /host", m.Name)
		}
	}
}
