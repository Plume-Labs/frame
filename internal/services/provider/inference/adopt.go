package inference

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	servicesv1beta1 "github.com/Plume-Labs/frame/api/services/v1beta1"
	"github.com/Plume-Labs/frame/internal/services/provider"
)

const (
	adoptParam         = "adopt"
	adoptPaused        = "paused"
	acceptChangesParam = "acceptChanges"
	endpointParam      = "endpoint"

	// adoptedByAnnotation holds the UID of the FrameService that adopted the
	// Deployment. It stands in for an owner reference: with one, deleting the
	// FrameService with --cascade=foreground would collect the server before
	// the finalizer could let go of it. A UID, so a FrameService recreated
	// under the same name is checked against the server again.
	adoptedByAnnotation = "services.plume-labs.io/adopted-by"
	// allowAdoptionAnnotation, "true", is the Deployment's own consent. Without
	// it, the right to create a FrameService would be the right to edit any
	// Deployment beside it, by the manager's hand.
	allowAdoptionAnnotation = "services.plume-labs.io/allow-adoption"
)

// managedElsewhere are the labels and annotations by which another tool says an
// object is its own.
var managedElsewhere = []string{
	"app.kubernetes.io/managed-by",
	"meta.helm.sh/release-name",
	"argocd.argoproj.io/instance",
	"argocd.argoproj.io/tracking-id",
	"kustomize.toolkit.fluxcd.io/name",
	"helm.toolkit.fluxcd.io/name",
}

// adopt manages a Deployment this provider did not create. It writes the
// adoption annotation, and the image and arguments of its one container; the
// Service and the claim are only read, and nothing gets an owner reference. The
// first pass refuses any change spec.parameters.acceptChanges does not name.
func (p *Provider) adopt(
	ctx context.Context, svc *servicesv1beta1.FrameService, cacheName string, m model, args []string,
) (provider.Result, error) {
	var d appsv1.Deployment
	if err := p.client.Get(ctx, client.ObjectKeyFromObject(svc), &d); apierrors.IsNotFound(err) {
		return provider.Result{
			Reason:  "NothingToAdopt",
			Message: fmt.Sprintf("no Deployment %s/%s", svc.Namespace, svc.Name),
		}, nil
	} else if err != nil {
		return provider.Result{}, fmt.Errorf("reading Deployment %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	if d.Annotations[allowAdoptionAnnotation] != "true" {
		if _, err := p.release(ctx, svc); err != nil {
			return provider.Result{}, err
		}
		return provider.Result{
			Reason:  "AdoptionNotAllowed",
			Message: fmt.Sprintf("the Deployment does not carry the annotation %s=true", allowAdoptionAnnotation),
		}, nil
	}
	if owner := ownerOf(&d); owner != "" {
		return provider.Result{Reason: "OwnedElsewhere", Message: "Deployment is managed by " + owner}, nil
	}
	var service corev1.Service
	if err := p.client.Get(ctx, client.ObjectKeyFromObject(svc), &service); client.IgnoreNotFound(err) != nil {
		return provider.Result{}, fmt.Errorf("reading Service %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	if problem := unadoptable(&d, &service, cacheName, m); problem != "" {
		return provider.Result{Reason: "NotAdoptable", Message: problem}, nil
	}

	want := d.DeepCopy()
	c := &want.Spec.Template.Spec.Containers[0]
	changes := map[string]string{}
	if wantImage := cmp.Or(m.Image, image); c.Image != wantImage {
		changes["image"] = fmt.Sprintf("image: %s, the model says %s", c.Image, wantImage)
		c.Image = wantImage
	}
	// The same flags in another order or spelling are left as they are: writing
	// them would restart the server for nothing.
	if diff := diffArgs(c.Args, args); len(diff) > 0 {
		maps.Copy(changes, diff)
		c.Args = args
	}

	if d.Annotations[adoptedByAnnotation] != string(svc.UID) {
		for name := range strings.SplitSeq(string(svc.Spec.Parameters[acceptChangesParam]), ",") {
			delete(changes, canonicalFlag(name))
		}
		if len(changes) > 0 {
			return provider.Result{
				Reason: "TemplateDiffers",
				Message: "adopting would change the running server, and parameters.acceptChanges does not say so: " +
					strings.Join(slices.Sorted(maps.Values(changes)), "; "),
			}, nil
		}
	}
	metav1.SetMetaDataAnnotation(&want.ObjectMeta, adoptedByAnnotation, string(svc.UID))
	if !equality.Semantic.DeepEqual(&d, want) {
		if err := p.client.Update(ctx, want); err != nil {
			return provider.Result{}, fmt.Errorf("updating Deployment %s/%s: %w", svc.Namespace, svc.Name, err)
		}
	}

	if want.Spec.Replicas != nil && *want.Spec.Replicas == 0 {
		return provider.Result{Reason: "Stopped", Message: "Deployment is scaled to zero"}, nil
	}
	// No Provisioned: deletionPolicy Delete removes what is listed there.
	result, err := p.readiness(ctx, svc, want, want.Spec.Selector.MatchLabels, nil)
	if err == nil && result.Ready {
		result.Reason, result.Message = "Adopted", "Deployment adopted; it serves without an API key"
	}
	return result, err
}

// release hands an adopted Deployment back, running as it is.
func (p *Provider) release(ctx context.Context, svc *servicesv1beta1.FrameService) (provider.Result, error) {
	var d appsv1.Deployment
	err := p.client.Get(ctx, client.ObjectKeyFromObject(svc), &d)
	if client.IgnoreNotFound(err) != nil {
		return provider.Result{}, fmt.Errorf("reading Deployment %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	if err == nil && d.Annotations[adoptedByAnnotation] == string(svc.UID) {
		delete(d.Annotations, adoptedByAnnotation)
		if err := p.client.Update(ctx, &d); err != nil {
			return provider.Result{}, fmt.Errorf("releasing Deployment %s/%s: %w", svc.Namespace, svc.Name, err)
		}
	}
	return provider.Result{Reason: "Paused", Message: "Deployment handed back; nothing is managed"}, nil
}

// refuseForeign keeps an instance that does not adopt off a Deployment it did not
// make: that takes the Deployment's consent, and it would add a second container,
// and a second GPU, to a running server.
func (p *Provider) refuseForeign(ctx context.Context, svc *servicesv1beta1.FrameService) (*provider.Result, error) {
	var d appsv1.Deployment
	if err := p.client.Get(ctx, client.ObjectKeyFromObject(svc), &d); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if metav1.IsControlledBy(&d, svc) {
		return nil, nil
	}
	return &provider.Result{
		Reason:  "ForeignDeployment",
		Message: fmt.Sprintf("Deployment %s was not made by Hearthrack: set parameters.adopt to manage it", svc.Name),
	}, nil
}

// ownerOf names what else manages the Deployment.
func ownerOf(d *appsv1.Deployment) string {
	if len(d.OwnerReferences) > 0 {
		return d.OwnerReferences[0].Kind + " " + d.OwnerReferences[0].Name
	}
	for _, key := range managedElsewhere {
		if v := cmp.Or(d.Labels[key], d.Annotations[key]); v != "" {
			return key + "=" + v
		}
	}
	return ""
}

// unadoptable says what about the Deployment or its Service this provider could
// not manage: everything here it relies on and never writes.
func unadoptable(d *appsv1.Deployment, service *corev1.Service, cacheName string, m model) string {
	spec := &d.Spec.Template.Spec
	if len(spec.Containers) != 1 || len(spec.InitContainers) > 0 {
		return "the pod must have one container and no init container"
	}
	c := &spec.Containers[0]
	if len(c.Command) > 0 {
		return "the container overrides the image's command"
	}
	if problem := undescribable(c); problem != "" {
		return problem
	}
	if d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		return "the strategy must be Recreate: a surge pod waits for the GPU the old one holds"
	}
	if !slices.ContainsFunc(spec.Volumes, func(v corev1.Volume) bool {
		return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == cacheName &&
			slices.ContainsFunc(c.VolumeMounts, func(vm corev1.VolumeMount) bool {
				return vm.Name == v.Name && vm.MountPath == modelMountPath
			})
	}) {
		return fmt.Sprintf("the claim %q is not mounted at %s", cacheName, modelMountPath)
	}
	if m.HFRepo != "" && !slices.Contains(c.Env, corev1.EnvVar{Name: "LLAMA_CACHE", Value: modelMountPath}) {
		return "hfRepo needs LLAMA_CACHE=" + modelMountPath
	}
	if len(service.Spec.Selector) == 0 ||
		!labels.SelectorFromSet(service.Spec.Selector).Matches(labels.Set(d.Spec.Template.Labels)) ||
		!slices.ContainsFunc(service.Spec.Ports, func(sp corev1.ServicePort) bool { return sp.Port == containerPort }) {
		return fmt.Sprintf("no Service %s selects the pod on port %d", d.Name, containerPort)
	}
	return ""
}

// undescribable says what about the container's settings an InferenceModel cannot
// say, so that writing the model's arguments could drop it: an API key, TLS, a
// narrower listener. It admits what is known rather than listing what protects, so
// a spelling or a flag this code has never seen is refused too. It never shows a
// value, and stops at the first unknown flag: what follows may be its secret.
func undescribable(c *corev1.Container) string {
	if len(c.EnvFrom) > 0 {
		return "envFrom may configure the server: name each variable"
	}
	for _, e := range c.Env {
		hostAsRendered := e.Name == "LLAMA_ARG_HOST" && e.Value == listenHost
		if strings.HasPrefix(e.Name, "LLAMA_") && e.Name != "LLAMA_CACHE" && !hostAsRendered {
			return fmt.Sprintf("the variable %s configures the server, and an InferenceModel cannot say so", e.Name)
		}
	}
	for i, a := range c.Args {
		if strings.Contains(strings.ReplaceAll(a, "$$", ""), "$(") {
			return "an argument is read from a variable"
		}
		if i == 0 && !flagPattern.MatchString(a) {
			return "the first argument is not a flag"
		}
		if flagPattern.MatchString(a) && !describable(canonicalFlag(a)) {
			name, _, _ := strings.Cut(a, "=")
			return fmt.Sprintf("the server has %s, which an InferenceModel cannot say", name)
		}
	}
	if !slices.Equal(parseArgs(c.Args)["--host"], []string{listenHost}) {
		return "--host must be given once, as " + listenHost
	}
	return ""
}

// renderedFlags are the flags serverArgs writes by itself.
var renderedFlags = []string{
	"--batch-size", "--cache-type-k", "--cache-type-v", "--ctx-size", "--gpu-layers", "--hf-repo", "--host",
	"--image-min-tokens", "--mmproj", "--model", "--n-cpu-moe", "--parallel", "--port", "--reasoning-budget",
	"--reasoning-budget-message", "--spec-draft-n-max", "--spec-type", "--threads", "--threads-batch", "--ubatch-size",
}

func describable(flag string) bool {
	_, extra := extraFlags[flag]
	return extra || slices.Contains(renderedFlags, flag)
}

// longFlags spells out the short flags a command line may use for the same thing.
var longFlags = map[string]string{
	"-b":             "--batch-size",
	"-c":             "--ctx-size",
	"-cmoe":          "--cpu-moe",
	"-ctk":           "--cache-type-k",
	"-ctv":           "--cache-type-v",
	"-hf":            "--hf-repo",
	"-kvu":           "--kv-unified",
	"-m":             "--model",
	"-mm":            "--mmproj",
	"-ncmoe":         "--n-cpu-moe",
	"-ngl":           "--gpu-layers",
	"--n-gpu-layers": "--gpu-layers",
	"-np":            "--parallel",
	"-ot":            "--override-tensor",
	"-t":             "--threads",
	"-tb":            "--threads-batch",
	"-ub":            "--ubatch-size",
}

func canonicalFlag(flag string) string { return cmp.Or(longFlags[flag], flag) }

var flagPattern = regexp.MustCompile(`^--?[a-zA-Z]`)

// parseArgs reads a command line into each flag's values, whatever its order.
func parseArgs(args []string) map[string][]string {
	out, flag := map[string][]string{}, ""
	for _, a := range args {
		if flagPattern.MatchString(a) {
			flag = canonicalFlag(a)
			out[flag] = append(out[flag], []string{}...)
			continue
		}
		out[flag] = append(out[flag], a)
	}
	return out
}

// diffArgs describes, by flag, where two command lines differ. It shows a value only
// for a flag this provider writes: any other may be a secret, or hold one.
func diffArgs(has, wants []string) map[string]string {
	a, b, diff := parseArgs(has), parseArgs(wants), map[string]string{}
	show := func(values []string, set bool) string {
		if !set {
			return "absent"
		}
		return fmt.Sprintf("%q", values)
	}
	for _, args := range []map[string][]string{a, b} {
		for flag := range args {
			av, aSet := a[flag]
			bv, bSet := b[flag]
			if aSet != bSet || !slices.Equal(av, bv) {
				if !describable(flag) {
					diff[flag] = "an argument an InferenceModel cannot say"
					continue
				}
				diff[flag] = fmt.Sprintf("%s: %s, the model says %s", flag, show(av, aSet), show(bv, bSet))
			}
		}
	}
	return diff
}

var (
	wholeNumber = regexp.MustCompile(`^[0-9]{1,6}$`)
	decimal     = regexp.MustCompile(`^[0-9]{1,4}(\.[0-9]{1,6})?$`)
)

// extraFlags are the flags InferenceModel.spec.extraArgs admits, and what each
// takes: nil is nothing. No pattern admits $, which the kubelet would expand.
var extraFlags = map[string]*regexp.Regexp{
	"--cpu-moe":         nil,
	"--jinja":           nil,
	"--kv-unified":      nil,
	"--metrics":         nil,
	"--gpu-layers":      wholeNumber,
	"--top-k":           wholeNumber,
	"--temp":            decimal,
	"--top-p":           decimal,
	"--min-p":           decimal,
	"-lm":               regexp.MustCompile(`^[a-z]{1,16}$`),
	"-lzm":              regexp.MustCompile(`^(on|off|auto)$`),
	"--override-tensor": regexp.MustCompile(`^([A-Za-z0-9_.*+?|()\[\]\\-]+=(CPU|CUDA[0-9])(,|\z))+$`),
}

// ValidateModel checks what the CRD's schema cannot: that extraArgs only holds
// flags Hearthrack admits.
func ValidateModel(spec servicesv1beta1.InferenceModelSpec) error {
	for flag, values := range parseArgs(spec.ExtraArgs) {
		pattern, known := extraFlags[flag]
		switch {
		case !known:
			return fmt.Errorf("spec.extraArgs: %q is not an admitted flag: those are %s",
				flag, strings.Join(slices.Sorted(maps.Keys(extraFlags)), ", "))
		case pattern == nil && len(values) > 0:
			return fmt.Errorf("spec.extraArgs: %s takes no value", flag)
		case pattern != nil && (len(values) != 1 || !pattern.MatchString(values[0])):
			return fmt.Errorf("spec.extraArgs: %s takes one value matching %s", flag, pattern)
		case spec.CPUMoELayers > 0 && (flag == "--cpu-moe" || flag == "--gpu-layers"):
			return fmt.Errorf("spec.extraArgs: %s is set by cpuMoELayers", flag)
		}
	}
	return nil
}
