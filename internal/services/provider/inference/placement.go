package inference

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// A placed instance is a model beside those that already serve: it has its own weights,
// and takes nothing from the others. Nothing that could reach them is left to the name
// it was given: it lives in a namespace set aside for it, where no Service, InferencePool
// or claim of theirs is, and admission holds it to what the machine has left.
//
// Creating that claim is granted there only: config/rbac/models_role.yaml.
//
// +kubebuilder:rbac:groups=metrics.k8s.io,resources=nodes,verbs=get
// +kubebuilder:rbac:groups=metrics.k8s.io,resources=pods,verbs=list

const (
	placementParam = "placement"
	placementCPU   = "cpu"

	// modelsNamespaceLabel marks a namespace set aside for placed instances. Whoever
	// discovers instances in a namespace finds one more there: it is the
	// administrator who says which namespace nobody looks into.
	modelsNamespaceLabel = "services.hearthrack.com/added-models"
	// TryAsAnnotation, on a dry run of a model, says where it would go, as
	// <namespace>/<serviceClass>/cpu: a model not in the catalog yet cannot
	// be asked about through a HearthService.
	TryAsAnnotation = "services.hearthrack.com/try-as"

	// DoesNotFit opens the warning of a dry run of a model no instance could serve.
	DoesNotFit = "inference estimate: does not fit: "

	gpuResource = corev1.ResourceName("nvidia.com/gpu")
	// cpuRequest is an instance's weight against the rest of the node when the CPU is
	// short: next to none. Its threads are its limit.
	cpuRequest = "100m"
	// memoryRequest is far under what it uses, which makes it the first pod the kubelet
	// evicts, and the kernel kills, when the node runs out: not one that was there
	// before. Its limit is what it needs, and what admission counts.
	memoryRequest = "128Mi"
	// memoryMargin is the share of a node's memory nothing is added to: a tenth. Its
	// readings leave out most of the page cache, where models are mapped, and the
	// other pods grow past what they reserve.
	memoryMargin = 10
	// admittedFor is how long an instance just admitted holds its room by itself:
	// by then it is in the cache.
	admittedFor = time.Minute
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
	case params[placementParam] != placementCPU:
		// It would take the card without the runtime class that makes it usable.
		return fmt.Errorf("parameters.placement is cpu: a model cannot be added on the card yet")
	case params[adoptParam] != "":
		return fmt.Errorf("parameters.placement is for a new instance, not an adopted one")
	case params["modelCache"] != "":
		return fmt.Errorf("parameters.placement takes no modelCache: the instance has its own")
	case m.HFRepo == "":
		return fmt.Errorf("model %q has no hfRepo: a new instance downloads its own weights", params["model"])
	}
	return nil
}

// Admit refuses a placed instance the machine has no room for, and a Strata one whose
// card is taken. It is asked at admission:
// later, its pod would wait, or take what another needs.
func (p *Provider) Admit(ctx context.Context, svc *servicesv1beta1.HearthService, sizing provider.Sizing) error {
	placement := string(svc.Spec.Parameters[placementParam])
	if placement == "" {
		// Size has reported a model that cannot be read.
		m, err := p.lookup(string(svc.Spec.Parameters["model"]))
		if err != nil || m.Strata == nil || svc.Spec.Parameters[adoptParam] != "" {
			return nil
		}
		return p.cardFree(ctx, svc)
	}
	if errs := validation.IsDNS1035Label(svc.Name); len(errs) > 0 || len(svc.Name) > maxPlacedName {
		return fmt.Errorf("metadata.name %q: at most %d lower-case letters, digits and dashes, starting with a letter",
			svc.Name, maxPlacedName)
	}
	req, err := admission.RequestFromContext(ctx)
	dryRun := err == nil && req.DryRun != nil && *req.DryRun
	return p.room(ctx, client.ObjectKeyFromObject(svc), string(svc.Spec.ServiceClass), sizing, !dryRun)
}

// SizeModel sizes a model that is not in the catalog yet.
func (p *Provider) SizeModel(ctx context.Context, m *servicesv1beta1.InferenceModel) (provider.Sizing, error) {
	params := map[string]string{"model": m.Name}
	at := strings.Split(m.Annotations[TryAsAnnotation], "/")
	switch {
	case len(at) == 3 && at[2] == placementCPU:
		params[placementParam] = at[2]
	case m.Annotations[TryAsAnnotation] != "":
		return provider.Sizing{}, fmt.Errorf("%s is <namespace>/<serviceClass>/cpu", TryAsAnnotation)
	case m.Spec.Strata != nil:
		params["modelCache"] = "its own" // an instance's to name
	case m.Spec.HFRepo != "":
		params[adoptParam] = yes
	}
	sizing, err := p.sizeOf(params, model(m.Spec))
	if err != nil || len(at) != 3 {
		return sizing, err
	}
	return sizing, p.room(ctx, client.ObjectKey{Namespace: at[0]}, at[1], sizing, false)
}

// unfinishedPods selects the pods that still hold what they asked for.
const unfinishedPods = "status.phase!=Succeeded,status.phase!=Failed"

// listPods lists the cluster's pods the selector keeps, from the apiserver's watch cache
// (resourceVersion 0): filtered there, and no quorum read of etcd.
func (p *Provider) listPods(ctx context.Context, list *corev1.PodList, selector string) error {
	return p.apiReader.List(ctx, list, &client.ListOptions{
		FieldSelector: fields.ParseSelectorOrDie(selector), Raw: &metav1.ListOptions{ResourceVersion: "0"},
	})
}

// admitted is an instance let in a moment ago.
type admitted struct {
	class string
	needs corev1.ResourceList
	until time.Time
}

func needsOf(sizing provider.Sizing) corev1.ResourceList {
	return corev1.ResourceList{
		corev1.ResourceMemory: resource.MustParse(sizing.Memory), corev1.ResourceCPU: resource.MustParse(sizing.CPU),
	}
}

// room says whether a node of the class can take the instance beside all that runs there,
// and keeps it if asked to. One at a time: two must not be told of the same room.
func (p *Provider) room(ctx context.Context, self client.ObjectKey, class string, sizing provider.Sizing, keep bool) error {
	p.admission.Lock()
	defer p.admission.Unlock()
	var ns corev1.Namespace
	if err := p.apiReader.Get(ctx, client.ObjectKey{Name: self.Namespace}, &ns); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("reading namespace %s: %w", self.Namespace, err)
	}
	if ns.Labels[modelsNamespaceLabel] != yes {
		return fmt.Errorf("namespace %q is not set aside for new models: an administrator creates it and labels it %s=true",
			self.Namespace, modelsNamespaceLabel)
	}
	var nodes corev1.NodeList
	if err := p.client.List(ctx, &nodes, client.MatchingLabels{serviceClassLabel: class}); err != nil {
		return fmt.Errorf("listing nodes: %w", err)
	}
	var list corev1.PodList
	if err := p.listPods(ctx, &list, "spec.nodeName!=,"+unfinishedPods); err != nil {
		return fmt.Errorf("listing pods: %w", err)
	}
	pods := list.Items
	promised, err := p.promised(ctx, self, class, pods)
	if err != nil {
		return err
	}
	used, err := p.podUse(ctx)
	if err != nil {
		return err
	}
	refusal := fmt.Errorf("no node of service class %s can take it", class)
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if n.Spec.Unschedulable {
			continue
		}
		if refusal = p.nodeRoom(ctx, n, pods, used, promised, self, sizing); refusal == nil {
			break
		}
	}
	if refusal == nil && keep {
		p.admitted[self] = admitted{class, needsOf(sizing), time.Now().Add(admittedFor)}
	}
	return refusal
}

// promised is what other placed instances of the class were told they may take, and whose
// pods do not say so yet. It counts on every node: none is chosen before a pod is.
func (p *Provider) promised(ctx context.Context, self client.ObjectKey, class string, pods []corev1.Pod) (corev1.ResourceList, error) {
	var list servicesv1beta1.HearthServiceList
	if err := p.client.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing instances: %w", err)
	}
	promises := map[client.ObjectKey]corev1.ResourceList{}
	for i := range list.Items {
		svc := &list.Items[i]
		params := provider.Params(svc.Spec.Parameters)
		if svc.Spec.Type != p.Type() || params[placementParam] == "" || string(svc.Spec.ServiceClass) != class {
			continue
		}
		// One stopped for good asks again before it starts.
		if ro := svc.Status.Rollout; ro != nil && ro.Failed != nil && ro.LastGood == nil && ro.Trying == nil {
			continue
		}
		if sizing, err := p.Size(params); err == nil {
			promises[client.ObjectKeyFromObject(svc)] = needsOf(sizing)
		}
	}
	for key, a := range p.admitted {
		if time.Now().After(a.until) {
			delete(p.admitted, key)
		} else if a.class == class {
			promises[key] = a.needs
		}
	}
	delete(promises, self)
	for i := range pods {
		if left, ok := promises[client.ObjectKey{Namespace: pods[i].Namespace, Name: pods[i].Labels["app"]}]; ok {
			subtract(left, podNeeds(&pods[i], pods[i].Namespace))
		}
	}
	out := corev1.ResourceList{}
	for _, left := range promises {
		addPositive(out, left)
	}
	return out, nil
}

func subtract(from, l corev1.ResourceList) {
	for r, q := range l {
		have := from[r]
		have.Sub(q)
		from[r] = have
	}
}

func addPositive(to, l corev1.ResourceList) {
	for r, q := range l {
		if q.Sign() > 0 {
			sum := to[r]
			sum.Add(q)
			to[r] = sum
		}
	}
}

// nodeRoom counts what the node really uses, and all that its pods reserve and do not
// use yet.
func (p *Provider) nodeRoom(
	ctx context.Context, n *corev1.Node, pods []corev1.Pod, used map[client.ObjectKey]corev1.ResourceList,
	promised corev1.ResourceList, self client.ObjectKey, sizing provider.Sizing,
) error {
	taken, err := p.nodeUse(ctx, n.Name)
	if err != nil {
		return err
	}
	if taken == nil {
		taken, used = corev1.ResourceList{}, nil // what pods use is not in there
	}
	for i := range pods {
		pod := &pods[i]
		if pod.Spec.NodeName != n.Name {
			continue
		}
		use := used[client.ObjectKeyFromObject(pod)]
		if self.Name != "" && pod.Namespace == self.Namespace && pod.Labels["app"] == self.Name {
			subtract(taken, use)
			continue
		}
		unused := podNeeds(pod, self.Namespace)
		subtract(unused, use)
		addPositive(taken, unused)
	}
	addPositive(taken, promised)
	for _, r := range []struct {
		name   corev1.ResourceName
		needed string
	}{{corev1.ResourceMemory, sizing.Memory}, {corev1.ResourceCPU, sizing.CPU}} {
		left := n.Status.Allocatable[r.name].DeepCopy()
		if r.name == corev1.ResourceMemory {
			left.Sub(*resource.NewQuantity(left.Value()/memoryMargin, resource.BinarySI))
		}
		left.Sub(taken[r.name])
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

// podNeeds is what a pod reserves, and one of the models namespace its limits. A model server's CPU is its limit: idle, it uses
// none, and it needs all of it at the next request.
func podNeeds(pod *corev1.Pod, models string) corev1.ResourceList {
	out := corev1.ResourceList{}
	for i := range pod.Spec.Containers {
		res := pod.Spec.Containers[i].Resources
		_, gpu := res.Limits[gpuResource]
		for _, r := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			q := res.Requests[r]
			if l, set := res.Limits[r]; set && (gpu || pod.Namespace == models) {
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
	addUse(out, usage)
	return out, nil
}

// podUse is the same for every pod.
func (p *Provider) podUse(ctx context.Context) (map[client.ObjectKey]corev1.ResourceList, error) {
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion("metrics.k8s.io/v1beta1")
	list.SetKind("PodMetricsList")
	err := p.apiReader.List(ctx, list)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading what pods use: %w", err)
	}
	out := map[client.ObjectKey]corev1.ResourceList{}
	for i := range list.Items {
		use := corev1.ResourceList{}
		containers, _, _ := unstructured.NestedSlice(list.Items[i].Object, "containers")
		for _, c := range containers {
			c, _ := c.(map[string]any)
			usage, _, _ := unstructured.NestedStringMap(c, "usage")
			addUse(use, usage)
		}
		out[client.ObjectKeyFromObject(&list.Items[i])] = use
	}
	return out, nil
}

func addUse(to corev1.ResourceList, usage map[string]string) {
	for k, v := range usage {
		if q, err := resource.ParseQuantity(v); err == nil {
			addPositive(to, corev1.ResourceList{corev1.ResourceName(k): q})
		}
	}
}

func placedCacheName(svcName string) string { return svcName + "-models" }

// ensureCache makes the volume a placed instance downloads to, twice the model so that
// the next one fits beside it. A pinned one is fetched by fetch.sh, which wants a margin
// free beside each, of a filesystem that keeps some of the volume to itself. It only
// grows. It is owned, unlike data: anyone may download it again,
// and no other instance can mount it (checkModelCache).
func (p *Provider) ensureCache(ctx context.Context, svc *servicesv1beta1.HearthService, m model) error {
	size := 2*diskMiB(m) + cpuOverheadMiB
	if m.HFRevision != "" {
		size = 2 * (diskMiB(m) + fetchMarginMiB) * 11 / 10
	}
	want := resource.MustParse(fmt.Sprintf("%dMi", size))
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
func setPlaced(c *corev1.Container, cpu bool, request string) {
	setHealthProbe(c)
	if cpu {
		delete(c.Resources.Limits, gpuResource)
		delete(c.Resources.Requests, gpuResource)
		c.Resources.Requests[corev1.ResourceCPU] = requestWithin(cmp.Or(request, cpuRequest), c.Resources.Limits[corev1.ResourceCPU])
		c.Resources.Requests[corev1.ResourceMemory] = resource.MustParse(memoryRequest)
	}
}

func setHealthProbe(c *corev1.Container) {
	if c.ReadinessProbe == nil {
		c.ReadinessProbe = &corev1.Probe{}
	}
	c.ReadinessProbe.HTTPGet = &corev1.HTTPGetAction{
		Path: "/health", Port: intstr.FromInt32(containerPort), Scheme: corev1.URISchemeHTTP,
	}
}
