package manifests

import (
	"path/filepath"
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
	checkPolicy(t, np)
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

// hostAllowlist is every host path node-updates may see, and where. Adding one
// is a change to the spec's boundary, not a detail: it must fail here first.
var hostAllowlist = map[string]string{
	"/var/lib/dpkg":           "/host/var/lib/dpkg",
	"/var/lib/apt":            "/host/var/lib/apt",
	"/etc/apt/sources.list":   "/host/etc/apt/sources.list",
	"/etc/apt/sources.list.d": "/host/etc/apt/sources.list.d",
	"/etc/apt/preferences.d":  "/host/etc/apt/preferences.d",
}

func checkHostMounts(t *testing.T, spec corev1.PodSpec) {
	t.Helper()
	hostPaths := map[string]*corev1.HostPathVolumeSource{}
	for _, v := range spec.Volumes {
		if v.HostPath != nil {
			hostPaths[v.Name] = v.HostPath
		}
	}
	seen := map[string]bool{}
	for _, m := range spec.Containers[0].VolumeMounts {
		hp := hostPaths[m.Name]
		if hp == nil {
			continue
		}
		seen[hp.Path] = true
		if want, ok := hostAllowlist[hp.Path]; !ok || m.MountPath != want {
			t.Errorf("host path %s mounted at %s is not in the allowlist", hp.Path, m.MountPath)
		}
		isDir := hp.Type != nil && *hp.Type == corev1.HostPathDirectory
		rro := m.RecursiveReadOnly != nil && *m.RecursiveReadOnly == corev1.RecursiveReadOnlyEnabled
		if !m.ReadOnly || m.MountPropagation != nil || (isDir && !rro) {
			t.Errorf("host mount %s is not a plain read-only mount (recursively, for a directory)", hp.Path)
		}
	}
	if len(hostPaths) != len(seen) || len(seen) != len(hostAllowlist) {
		t.Errorf("host paths mounted %v, want exactly %v", seen, hostAllowlist)
	}
}

// checkPolicy: no egress at all, ingress only from the monitoring namespace on the metrics port.
func checkPolicy(t *testing.T, np networkingv1.NetworkPolicy) {
	t.Helper()
	types := map[networkingv1.PolicyType]bool{}
	for _, p := range np.Spec.PolicyTypes {
		types[p] = true
	}
	if !types[networkingv1.PolicyTypeEgress] || len(np.Spec.Egress) != 0 {
		t.Error("egress is not denied")
	}
	if !types[networkingv1.PolicyTypeIngress] || len(np.Spec.Ingress) != 1 {
		t.Fatal("ingress is not restricted to one rule")
	}
	rule := np.Spec.Ingress[0]
	if len(rule.From) != 1 || rule.From[0].PodSelector != nil || rule.From[0].IPBlock != nil ||
		rule.From[0].NamespaceSelector == nil ||
		len(rule.From[0].NamespaceSelector.MatchLabels) != 1 ||
		rule.From[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "monitoring" {
		t.Error("ingress is open to more than the monitoring namespace")
	}
	if len(rule.Ports) != 1 || rule.Ports[0].Port == nil || rule.Ports[0].Port.IntValue() != 9478 {
		t.Error("ingress is open on more than the metrics port")
	}
}
