package inference

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	servicesv1beta1 "github.com/Plume-Labs/frame/api/services/v1beta1"
	"github.com/Plume-Labs/frame/internal/services/provider"
)

// A placed instance is a model beside those that already serve: it has its own weights,
// and takes nothing from the others. Nothing that could reach them is left to the name
// it was given: it lives in a namespace set aside for it, where no Service, InferencePool
// or claim of theirs is, and admission holds it to what the machine has left.
//
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=create
// +kubebuilder:rbac:groups=metrics.k8s.io,resources=nodes,verbs=get

const (
	placementParam = "placement"
	placementGPU   = "gpu"
	placementCPU   = "cpu"

	// modelsNamespaceLabel marks a namespace set aside for placed instances. Whoever
	// discovers instances in a namespace finds one more there: it is the
	// administrator who says which namespace nobody looks into.
	modelsNamespaceLabel = "services.plume-labs.io/added-models"
	// TryAsAnnotation, on a dry run of a model, says where it would go, as
	// <namespace>/<serviceClass>/<placement>: a model not in the catalog yet cannot
	// be asked about through a FrameService.
	TryAsAnnotation = "services.plume-labs.io/try-as"

	// DoesNotFit opens the warning of a dry run of a model no instance could serve.
	DoesNotFit = "inference estimate: does not fit: "

	gpuResource = corev1.ResourceName("nvidia.com/gpu")
	// cpuRequest is an instance's weight against the rest of the node when the CPU is
	// short: next to none. Its threads are its limit.
	cpuRequest = "100m"
	// cpuOverheadMiB is llama.cpp's own buffers, beside weights and cache.
	cpuOverheadMiB = 1024
	// maxCPUContext keeps the arithmetic of the cache far from overflowing.
	maxCPUContext = 1 << 24
	// maxPlacedName leaves room for the suffixes of what it names.
	maxPlacedName = 48
)

// cpuOnlyArgs come last, so that no flag of the model's wins over them.
var cpuOnlyArgs = []string{"--device", "none", "-ngl", "0", "--no-kv-offload", "--no-op-offload", "--no-mmproj-offload"}

// cpuOnlyEnv hides the card: on a node whose default runtime is NVIDIA's, the image's
// own environment shows it to a pod that asked for none.
var cpuOnlyEnv = []corev1.EnvVar{{Name: "NVIDIA_VISIBLE_DEVICES", Value: "void"}, {Name: "CUDA_VISIBLE_DEVICES", Value: "-1"}}

func cpuOnly(args []string) bool {
	return len(args) >= len(cpuOnlyArgs) && slices.Equal(args[len(args)-len(cpuOnlyArgs):], cpuOnlyArgs)
}

// diskMiB is the size of a model's files.
func diskMiB(m model) int64 {
	if m.CPUMoELayers > 0 {
		return m.WeightsMiB + m.HostMemoryMiB
	}
	return m.WeightsMiB
}

// onCPU is a model with nothing on the card.
func onCPU(m model) model {
	m.WeightsMiB = diskMiB(m)
	m.CPUMoELayers, m.HostMemoryMiB = 0, 0
	m.Threads = threads(m)
	return m
}

func validatePlacement(params map[string]string, m model) error {
	switch {
	case params[placementParam] == "":
		return nil
	case params[adoptParam] != "":
		return fmt.Errorf("parameters.placement is for a new instance, not an adopted one")
	case params["modelCache"] != "":
		return fmt.Errorf("parameters.placement takes no modelCache: the instance has its own")
	case m.HFRepo == "":
		return fmt.Errorf("model %q has no hfRepo: a new instance downloads its own weights", params["model"])
	}
	return nil
}

// Admit refuses a placed instance the machine has no room for. It is asked at admission:
// later, its pod would wait, or take what another needs.
func (p *Provider) Admit(ctx context.Context, svc *servicesv1beta1.FrameService, sizing provider.Sizing) error {
	placement := string(svc.Spec.Parameters[placementParam])
	if placement == "" {
		return nil
	}
	if errs := validation.IsDNS1035Label(svc.Name); len(errs) > 0 || len(svc.Name) > maxPlacedName {
		return fmt.Errorf("metadata.name %q: at most %d lower-case letters, digits and dashes, starting with a letter",
			svc.Name, maxPlacedName)
	}
	return p.room(ctx, svc.Namespace, svc.Name, string(svc.Spec.ServiceClass), placement, sizing)
}

// SizeModel sizes a model that is not in the catalog yet.
func (p *Provider) SizeModel(ctx context.Context, m *servicesv1beta1.InferenceModel) (provider.Sizing, error) {
	params := map[string]string{"model": m.Name}
	at := strings.Split(m.Annotations[TryAsAnnotation], "/")
	switch {
	case len(at) == 3 && (at[2] == placementCPU || at[2] == placementGPU):
		params[placementParam] = at[2]
	case m.Annotations[TryAsAnnotation] != "":
		return provider.Sizing{}, fmt.Errorf("%s is <namespace>/<serviceClass>/<gpu or cpu>", TryAsAnnotation)
	case m.Spec.HFRepo != "":
		params[adoptParam] = "true"
	}
	sizing, err := p.sizeOf(params, model(m.Spec))
	if err != nil || len(at) != 3 {
		return sizing, err
	}
	return sizing, p.room(ctx, at[0], "", at[1], at[2], sizing)
}

// room says whether a node of the class can take the instance beside all that runs there.
func (p *Provider) room(ctx context.Context, namespace, name, class, placement string, sizing provider.Sizing) error {
	var ns corev1.Namespace
	if err := p.apiReader.Get(ctx, client.ObjectKey{Name: namespace}, &ns); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("reading namespace %s: %w", namespace, err)
	}
	if ns.Labels[modelsNamespaceLabel] != "true" {
		return fmt.Errorf("namespace %q is not set aside for new models: an administrator creates it and labels it %s=true",
			namespace, modelsNamespaceLabel)
	}
	var nodes corev1.NodeList
	if err := p.client.List(ctx, &nodes, client.MatchingLabels{serviceClassLabel: class}); err != nil {
		return fmt.Errorf("listing nodes: %w", err)
	}
	var pods corev1.PodList
	if err := p.client.List(ctx, &pods); err != nil {
		return fmt.Errorf("listing pods: %w", err)
	}
	refusal := fmt.Errorf("no node of service class %s can take it", class)
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if n.Spec.Unschedulable {
			continue
		}
		err := p.nodeRoom(ctx, n, pods.Items, namespace, name, placement, sizing)
		if err == nil {
			return nil
		}
		refusal = err
	}
	return refusal
}

// nodeRoom counts what the node's pods reserve, and what they really use: a pod may use
// more than it reserves, and reserve what it does not use yet.
func (p *Provider) nodeRoom(
	ctx context.Context, n *corev1.Node, pods []corev1.Pod, namespace, name, placement string, sizing provider.Sizing,
) error {
	taken, own := corev1.ResourceList{}, corev1.ResourceList{}
	var holders []string
	for i := range pods {
		pod := &pods[i]
		if pod.Spec.NodeName != n.Name || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		into := taken
		if name != "" && pod.Namespace == namespace && pod.Labels["app"] == name {
			into = own
		}
		needs := podNeeds(pod, namespace)
		for r, q := range needs {
			sum := into[r]
			sum.Add(q)
			into[r] = sum
		}
		if g := needs[gpuResource]; !g.IsZero() {
			holders = append(holders, pod.Namespace+"/"+pod.Name)
		}
	}
	used, err := p.nodeUse(ctx, n.Name)
	if err != nil {
		return err
	}
	if placement == placementGPU {
		if left := free(n, gpuResource, taken, nil, nil); left.CmpInt64(1) < 0 {
			return fmt.Errorf("no free GPU on node %s: held by %s", n.Name, cmp.Or(strings.Join(holders, ", "), "nothing, it has none"))
		}
	}
	for _, r := range []struct {
		name   corev1.ResourceName
		needed string
	}{{corev1.ResourceMemory, sizing.Memory}, {corev1.ResourceCPU, sizing.CPU}} {
		left := free(n, r.name, taken, used, own)
		if needed := resource.MustParse(r.needed); needed.Cmp(left) > 0 {
			amount := fmt.Sprintf("%dMi", max(0, left.Value())/bytesPerMiB)
			if r.name == corev1.ResourceCPU {
				amount = fmt.Sprintf("%dm", max(0, left.MilliValue()))
			}
			return fmt.Errorf("needs %s of %s and node %s has %s left", r.needed, r.name, n.Name, amount)
		}
	}
	return nil
}

func free(n *corev1.Node, r corev1.ResourceName, taken, used, own corev1.ResourceList) resource.Quantity {
	left, gone, real := n.Status.Allocatable[r].DeepCopy(), taken[r], used[r].DeepCopy()
	real.Sub(own[r])
	if real.Cmp(gone) > 0 {
		gone = real
	}
	left.Sub(gone)
	return left
}

// podNeeds is what a pod reserves. A model server's CPU is its limit: idle, it uses
// none, and it needs all of it at the next request.
func podNeeds(pod *corev1.Pod, models string) corev1.ResourceList {
	out := corev1.ResourceList{}
	for i := range pod.Spec.Containers {
		res := pod.Spec.Containers[i].Resources
		_, gpu := res.Limits[gpuResource]
		for _, r := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, gpuResource} {
			q := res.Requests[r]
			if l, set := res.Limits[r]; set && (gpu || r == gpuResource || pod.Namespace == models) {
				q = l
			}
			sum := out[r]
			sum.Add(q)
			out[r] = sum
		}
	}
	return out
}

// nodeUse is metrics-server's reading, and nothing on a cluster without one.
func (p *Provider) nodeUse(ctx context.Context, node string) (corev1.ResourceList, error) {
	m := &unstructured.Unstructured{}
	m.SetAPIVersion("metrics.k8s.io/v1beta1")
	m.SetKind("NodeMetrics")
	err := p.apiReader.Get(ctx, client.ObjectKey{Name: node}, m)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading what node %s uses: %w", node, err)
	}
	usage, _, _ := unstructured.NestedStringMap(m.Object, "usage")
	out := corev1.ResourceList{}
	for k, v := range usage {
		if q, err := resource.ParseQuantity(v); err == nil {
			out[corev1.ResourceName(k)] = q
		}
	}
	return out, nil
}

func placedCacheName(svcName string) string { return svcName + "-models" }

// ensureCache makes the volume a placed instance downloads to, twice the model so that
// the next one fits beside it. It is owned, unlike data: anyone may download it again,
// and no other instance can mount it (checkModelCache).
func (p *Provider) ensureCache(ctx context.Context, svc *servicesv1beta1.FrameService, m model) error {
	want := resource.MustParse(fmt.Sprintf("%dMi", 2*diskMiB(m)+cpuOverheadMiB))
	pvc := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{Namespace: svc.Namespace, Name: placedCacheName(svc.Name)}
	err := p.apiReader.Get(ctx, key, pvc)
	if apierrors.IsNotFound(err) {
		pvc = &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: want}},
			},
		}
		if err := controllerutil.SetControllerReference(svc, pvc, p.client.Scheme()); err != nil {
			return err
		}
		return p.client.Create(ctx, pvc)
	}
	if err != nil {
		return err
	}
	if err := ensureOwn(svc, "PersistentVolumeClaim", pvc); err != nil {
		return err
	}
	if have := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; have.Cmp(want) < 0 {
		patch := client.MergeFrom(pvc.DeepCopy())
		pvc.Spec.Resources.Requests[corev1.ResourceStorage] = want
		return p.client.Patch(ctx, pvc, patch)
	}
	return nil
}

// setPlaced gives a placed instance's container what the others do without. The probe
// tells a server that answers from one that is still downloading.
func setPlaced(c *corev1.Container, cpu bool) {
	if c.ReadinessProbe == nil {
		c.ReadinessProbe = &corev1.Probe{}
	}
	c.ReadinessProbe.HTTPGet = &corev1.HTTPGetAction{
		Path: "/health", Port: intstr.FromInt32(containerPort), Scheme: corev1.URISchemeHTTP,
	}
	if cpu {
		delete(c.Resources.Limits, gpuResource)
		delete(c.Resources.Requests, gpuResource)
		c.Resources.Requests[corev1.ResourceCPU] = resource.MustParse(cpuRequest)
	}
}
