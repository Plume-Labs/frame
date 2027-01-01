package inference

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

const (
	yes                = "true"
	no                 = "false"
	adoptParam         = provider.AdoptParameter
	adoptPaused        = "paused"
	acceptChangesParam = "acceptChanges"
	endpointParam      = "endpoint"

	// allowAdoptionAnnotation, "true", is the Deployment's own consent. Without
	// it, the right to create a HearthService would be the right to edit any
	// Deployment beside it, by the manager's hand.
	allowAdoptionAnnotation = "services.hearthrack.com/allow-adoption"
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

// adopt manages a Deployment this provider did not create. All it ever writes is the
// image and arguments of its one container, and only as parameters.acceptChanges
// approves. Nothing is marked as ours, and nothing gets an owner reference: with one,
// deleting the HearthService with --cascade=foreground would collect the server.
//
// nolint:gocyclo // one refusal after another, before the only write
func (p *Provider) adopt(
	ctx context.Context, svc *servicesv1beta1.HearthService, cacheName string, m model, args []string,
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
	if d.Annotations[allowAdoptionAnnotation] != yes {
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
	if owners := service.OwnerReferences; len(owners) > 0 {
		return provider.Result{
			Reason: "OwnedElsewhere", Message: "Service is managed by " + owners[0].Kind + " " + owners[0].Name,
		}, nil
	}
	if problem := unadoptable(&d, &service, cacheName, m); problem != "" {
		return provider.Result{Reason: "NotAdoptable", Message: problem}, nil
	}

	want := d.DeepCopy()
	c := &want.Spec.Template.Spec.Containers[0]
	live := newSettings(svc, c.Image, c.Args, provider.Sizing{})
	var changes []string
	if !sameImage(c.Image, m.Image) {
		changes = append(changes, fmt.Sprintf("image: %s, the model says %s", c.Image, m.Image))
		c.Image = m.Image
	}
	// The same flags in another order or spelling are left as they are: writing
	// them would restart the server for nothing.
	if diff := diffArgs(c.Args, args); len(diff) > 0 {
		changes = append(changes, slices.Sorted(maps.Values(diff))...)
		c.Args = args
	}
	asked := newSettings(svc, c.Image, c.Args, provider.Sizing{})

	// A trial follows what runs, not what is asked: a second change that waits for
	// approval must not leave the server on a first one that failed.
	ro, liveFP, askedFP := rolloutOf(svc), fingerprint(d.UID, &live), fingerprint(d.UID, &asked)
	liveIsGood := ro.LastGood != nil && fingerprint(d.UID, ro.LastGood) == liveFP
	podLabels := d.Spec.Selector.MatchLabels
	ro.Pending = nil
	if tried(ro.Failed, liveFP) && !ro.Failed.Restored && ro.LastGood != nil {
		// The one write nobody approves: undoing one that was, and only while the
		// server is still as that one left it.
		c.Image, c.Args = ro.LastGood.Image, ro.LastGood.Args
		if err := p.client.Update(ctx, want); err != nil {
			return provider.Result{}, fmt.Errorf("rolling back Deployment %s/%s: %w", svc.Namespace, svc.Name, err)
		}
		ro.Failed.Restored = true
		return provider.Result{
			Reason: reasonRolledBack, Message: "the last settings that worked are loading", RequeueAfter: trialRequeue,
		}, nil
	}
	if ro.Failed != nil && liveIsGood {
		ro.Failed.Restored = true
	}

	differs := ""
	var missing *unfetched
	if len(changes) > 0 && loadsOtherFiles(m, live.Args, args) {
		if losesImages(live.Args, args) {
			changes = append(changes, "images: the model names no mmproj, so the server will not read any")
		}
		var err error
		if missing, err = p.fetch(ctx, svc, &d, cacheName, m); err != nil {
			return provider.Result{}, err
		}
	}
	if missing != nil {
		// One restart, once they are there: whatever else changes waits with them.
		want, ro.Pending, differs = &d, missing.pending, missing.message
	} else if len(changes) > 0 {
		approval := approvalOf(&d, c)
		if string(svc.Spec.Parameters[acceptChangesParam]) == approval {
			// What to return to is what runs now, if it serves.
			if !liveIsGood && d.Status.ReadyReplicas > 0 {
				if err := p.trial(ctx, svc, podLabels, "", p.askAs(svc, p.ask)); err == nil {
					live.Parameters = nil // those are already the new ones
					p.succeed(svc, live)
				}
			}
			if err := p.begin(ctx, svc, askedFP); err != nil {
				return provider.Result{}, err
			}
			if err := p.client.Update(ctx, want); err != nil {
				return provider.Result{}, fmt.Errorf("updating Deployment %s/%s: %w", svc.Namespace, svc.Name, err)
			}
			live, liveFP = asked, askedFP
		} else {
			want = &d
			ro.Pending = &servicesv1beta1.RolloutPending{Code: approval, Changes: changes}
			differs = fmt.Sprintf("the server is not what the model says, and is left as it is; to restart it with "+
				"these changes, set parameters.acceptChanges to %q: %s", approval, strings.Join(changes, "; "))
		}
	}
	if ro.Trying != nil && ro.Trying.Settings != liveFP {
		ro.Trying = nil // changed by hand since
	}

	result := provider.Result{Reason: "Stopped", Message: "Deployment is scaled to zero"}
	if want.Spec.Replicas == nil || *want.Spec.Replicas > 0 {
		var err error
		if result, err = p.readiness(ctx, svc, want, podLabels, nil); err != nil {
			return result, err
		}
		if result.Ready {
			result.Reason, result.Message = "Adopted", "Deployment adopted; it serves without an API key"
		}
		if result.Ready && differs == "" && ro.Trying == nil {
			if liveIsGood {
				ro.LastGood.Parameters, ro.Failed = live.Parameters, nil
			} else if err := p.trial(ctx, svc, podLabels, "", p.askAs(svc, p.ask)); err == nil {
				p.succeed(svc, live)
			}
		}
		rolledBack := differs != "" && tried(ro.Failed, askedFP) && liveIsGood
		if result, err = p.judge(ctx, svc, liveFP, live, rolledBack, podLabels, "", result); err != nil || rolledBack {
			return result, err
		}
	} else if ro.Trying != nil {
		// Stopped is not failing: the trial starts over with the server.
		ro.Trying.Since = metav1.Now()
	}
	if differs != "" && result.Reason != provider.ReasonRollingBack {
		return provider.Result{Reason: "TemplateDiffers", Message: differs, RequeueAfter: result.RequeueAfter}, nil
	}
	return result, nil
}

// approvalOf names one change to one Deployment as it stands. The generation is what
// makes an approval serve once: applying it moves on, and so does undoing it by hand.
func approvalOf(d *appsv1.Deployment, want *corev1.Container) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %d %q %q", d.UID, d.Generation, want.Image, want.Args))
	return hex.EncodeToString(sum[:8])
}

// sameImage compares by digest where both have one: a tag or a mirror beside it
// changes nothing that runs.
func sameImage(a, b string) bool {
	_, da, _ := strings.Cut(a, "@")
	_, db, _ := strings.Cut(b, "@")
	return a == b || (da != "" && da == db)
}

// foreignObject is an object where this instance would write one, and that it did
// not make. Writing it would lend the manager's rights to whoever may create a
// HearthService.
type foreignObject struct{ kind, name string }

func (f *foreignObject) Error() string {
	return fmt.Sprintf("%s %s exists and is not this HearthService's: delete it, or name the HearthService otherwise. "+
		"Only a Deployment set up by hand can be taken over, with parameters.adopt", f.kind, f.name)
}

// ensureOwn refuses an object that exists and that svc does not control.
func ensureOwn(svc *servicesv1beta1.HearthService, kind string, o client.Object) error {
	if o.GetResourceVersion() != "" && !metav1.IsControlledBy(o, svc) && !keyGiven(svc, o) {
		return &foreignObject{kind, o.GetName()}
	}
	return nil
}

// ensureOwnAll checks everything Reconcile writes before it writes any of it. Each
// write checks again, on what it is about to overwrite.
func (p *Provider) ensureOwnAll(ctx context.Context, svc *servicesv1beta1.HearthService) error {
	for _, o := range []struct {
		kind, name string
		object     client.Object
	}{
		{"Deployment", svc.Name, &appsv1.Deployment{}},
		{"Service", svc.Name, &corev1.Service{}},
		{"Secret", apiKeySecretName(svc.Name), &corev1.Secret{}},
	} {
		err := p.client.Get(ctx, client.ObjectKey{Namespace: svc.Namespace, Name: o.name}, o.object)
		// A Secret this manager may not read, ensureAPIKey reports.
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading %s %s/%s: %w", o.kind, svc.Namespace, o.name, err)
		}
		if err := ensureOwn(svc, o.kind, o.object); err != nil {
			return err
		}
	}
	return nil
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
	"--alias", "--batch-size", "--cache-type-k", "--cache-type-v", "--ctx-size", "--gpu-layers", "--hf-repo", "--host",
	"--image-min-tokens", "--mmproj", "--model", "--n-cpu-moe", "--no-mmproj", "--parallel", "--port", "--reasoning-budget",
	"--reasoning-budget-message", "--spec-draft-n-max", "--spec-type", "--threads", "--threads-batch", "--ubatch-size",
}

func describable(flag string) bool {
	_, extra := extraFlags[flag]
	return extra || slices.Contains(renderedFlags, flag)
}

// longFlags spells out the short flags a command line may use for the same thing.
var longFlags = map[string]string{
	"-a":             "--alias",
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
	"--cache-reuse":     wholeNumber,
	"--temp":            decimal,
	"--top-p":           decimal,
	"--min-p":           decimal,
	"-lm":               regexp.MustCompile(`^[a-z]{1,16}$`),
	"-lzm":              regexp.MustCompile(`^(on|off|auto)$`),
	"--override-tensor": regexp.MustCompile(`^([A-Za-z0-9_.*+?|()\[\]\\-]+=(CPU|CUDA[0-9])(,|\z))+$`),
}

// ValidateModel checks what the CRD's schema cannot: that extraArgs only holds
// flags Hearthrack admits, and that hfFile is where a model starts.
func ValidateModel(spec servicesv1beta1.InferenceModelSpec) error {
	if part := splitPart.FindStringSubmatch(spec.HFFile); part != nil && (part[2] != "00001" || part[3] > maxParts) {
		return fmt.Errorf("spec.hfFile: %q is not the first of at most %s parts", spec.HFFile, maxParts)
	}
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
