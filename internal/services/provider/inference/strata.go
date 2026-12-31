package inference

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// Strata is the second engine: a model with a strata block runs on it, every other one
// on llama.cpp. It takes its settings from the environment, downloads and converts its
// own weights, and fits itself to the card.

const (
	strataContainerName = "strata"
	// strataDataPath holds the weights, their converted form and the settings it saves.
	strataDataPath   = "/data"
	strataShmVolume  = "shm"
	strataShmPath    = "/dev/shm"
	strataAPIKeyVar  = "API_KEY"
	strataStopSecond = int64(120)
	// strataStartMinutes covers a first start, which downloads and converts: half an
	// hour was measured.
	strataStartMinutes = 60
	strataPython       = "/opt/strata/terminal/python/bin/python3"
	strataProbeSeconds = 5
	// strataDeadMinutes is how long the engine may be gone. Loading took over four minutes,
	// and is tried three times.
	strataDeadMinutes = 15
	// nvidiaRuntimeClass is what makes the card usable in the pod.
	nvidiaRuntimeClass = "nvidia"

	// strataVolumeAnnotation, on a claim, names the one HearthService that may have it.
	// Strata writes there as root: without its owner's consent, the right to create a
	// HearthService would be the right to overwrite any volume beside it.
	strataVolumeAnnotation = "services.hearthrack.com/strata-volume-of"

	// strataMaxParallel is how many requests its engine answers at once.
	strataMaxParallel = 8
	// strataParallelVar is set for a pod that strata.py starts, and only then.
	strataParallelVar = "PARALLEL"
	strataMTPVar      = "MTP"
	strataMTPName     = "prepare-mtp"
	strataBudgetVar   = "REASONING_BUDGET"
	strataOn          = "on"
	strataOff         = "off"

	reasonEngineChange       = "EngineChange"
	reasonVolumeNotDedicated = provider.ReasonVolumeNotDedicated
)

//go:embed strata.py
var strataScript string

// strataBudgetScript is strata.py for a model with a reasoningBudget. The line is not in
// strata.py, whose text is in the pods: changing it restarts every server it started.
var strataBudgetScript = strings.Replace(strataScript, "    return cfg\n",
	"    cfg[\"reasoning_budget_tokens\"] = int(env[\""+strataBudgetVar+"\"])\n    return cfg\n", 1)

// strataShmSize is what its processes exchange through: the runtime's 64Mi is too small.
var strataShmSize = resource.MustParse("2Gi")

// sizeStrata is sizeOf for Strata. It places its layers and cache by itself within what
// the model says it takes, so there is no KV arithmetic to do here.
func (p *Provider) sizeStrata(params map[string]string, m model) (provider.Sizing, error) {
	name := params["model"]
	for _, unused := range []string{adoptParam, placementParam} {
		if params[unused] != "" {
			return provider.Sizing{}, fmt.Errorf("model %q runs on Strata, which has no parameters.%s", name, unused)
		}
	}
	if c := params["modelCache"]; c == "" || c == defaultModelCache {
		return provider.Sizing{}, fmt.Errorf("model %q runs on Strata, which writes to its volume: "+
			"parameters.modelCache must name one of its own, and not %s", name, defaultModelCache)
	}
	if m.Image == "" || m.HostMemoryMiB == 0 {
		return provider.Sizing{}, fmt.Errorf("model %q runs on Strata and needs image and hostMemoryMiB", name)
	}
	if m.Parallel > strataMaxParallel {
		return provider.Sizing{}, fmt.Errorf("model %q runs on Strata, which answers at most %d requests at once", name, strataMaxParallel)
	}
	if strataPinned(m) && (m.Strata.Family != "qwen4-35b-a3b" || !strings.HasPrefix(m.Strata.Model, "UD-")) {
		return provider.Sizing{}, fmt.Errorf("model %q: parallel, mtp, prefill, conversationCacheMiB and reasoningBudget are for the UD- models "+
			"of Strata's family qwen4-35b-a3b", name)
	}
	if m.ReasoningBudget != nil && *m.ReasoningBudget < 1 {
		return provider.Sizing{}, fmt.Errorf("model %q runs on Strata, whose reasoningBudget is at least 1", name)
	}
	if _, err := resolveContextLength(params, m); err != nil {
		return provider.Sizing{}, err
	}
	if m.WeightsMiB > p.gpuMemoryMiB {
		return provider.Sizing{}, fmt.Errorf("model %q needs %dMi, and the GPU has %dMi", name, m.WeightsMiB, p.gpuMemoryMiB)
	}
	return provider.Sizing{
		GPU: "1", GPUMemory: fmt.Sprintf("%dMi", m.WeightsMiB),
		CPU: strconv.Itoa(int(threads(m))), Memory: fmt.Sprintf("%dMi", m.HostMemoryMiB),
	}, nil
}

// strataPinned says whether the model asks for what Strata's launcher cannot do. strata.py
// then starts the server, on the image's own engine.
func strataPinned(m model) bool {
	return m.Parallel > 0 || m.Strata.MTP || m.Strata.Prefill > 0 || m.Strata.ConversationCacheMiB > 0 ||
		m.ReasoningBudget != nil
}

// strataEnv is the whole of Strata's settings, nil for a llama.cpp model. Strata saves
// them on its volume, where one left out would keep its last value: each is always given.
func strataEnv(params map[string]string, m model, contextLength int64) map[string]string {
	if m.Strata == nil {
		return nil
	}
	onOff := func(on bool) string {
		if on {
			return strataOn
		}
		return strataOff
	}
	env := map[string]string{
		"FAMILY":  m.Strata.Family,
		"MODEL":   m.Strata.Model,
		"CONTEXT": strconv.FormatInt(contextLength, 10),
		"VISION":  onOff(m.Strata.Vision && params[imagesParam] != no),
		"TUNE":    "skip",
		"PORT":    strconv.Itoa(containerPort),
	}
	if strataPinned(m) {
		env[strataParallelVar] = strconv.Itoa(int(max(m.Parallel, 1)))
		env[strataMTPVar] = onOff(m.Strata.MTP)
		env["PREFILL"] = strconv.Itoa(int(m.Strata.Prefill))
		env["CONVERSATION_CACHE_MIB"] = strconv.Itoa(int(m.Strata.ConversationCacheMiB))
	}
	if m.ReasoningBudget != nil {
		env[strataBudgetVar] = strconv.Itoa(int(*m.ReasoningBudget))
	}
	return env
}

// strataCommand has tini, as the image does, pass the stop signal on.
func strataCommand(script, what string) []string {
	return []string{"/usr/bin/tini", "--", strataPython, "-c", script, what}
}

// setStrataMTP has the files MTP drafts with made once on the volume, before the server
// starts: without the card, nor the key.
func setStrataMTP(spec *corev1.PodSpec, run settings, sizing provider.Sizing) {
	if run.Env[strataMTPVar] != strataOn {
		spec.InitContainers = nil
		return
	}
	if len(spec.InitContainers) == 0 {
		spec.InitContainers = []corev1.Container{{Name: strataMTPName}}
	}
	c := &spec.InitContainers[0]
	c.Image = run.Image
	c.Command = strataCommand(strataScript, "prepare")
	// The image asks for every card, and the runtime gives them.
	c.Env = []corev1.EnvVar{{Name: "NVIDIA_VISIBLE_DEVICES", Value: "void"}}
	c.VolumeMounts = []corev1.VolumeMount{{Name: modelCacheVolumeName, MountPath: strataDataPath}}
	setContainerResources(c, sizing, run.Parameters[cpuRequestParam]) // the server's, so that the pod asks for no more
	delete(c.Resources.Limits, gpuResource)
	delete(c.Resources.Requests, gpuResource)
	setStrataSecurityContext(c)
}

// setStrataSecurityContext leaves the image root, and its root filesystem, which it writes to.
func setStrataSecurityContext(c *corev1.Container) {
	if c.SecurityContext == nil {
		c.SecurityContext = &corev1.SecurityContext{}
	}
	c.SecurityContext.AllowPrivilegeEscalation = new(false)
	c.SecurityContext.Capabilities = &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}
}

// setStrata makes spec Strata's pod. The fields it leaves alone are the API server's.
func setStrata(spec *corev1.PodSpec, claim, apiKeySecret string, run settings, sizing provider.Sizing) {
	spec.AutomountServiceAccountToken = new(false)
	// Without it, a Service named strata puts STRATA_* variables in the pod.
	spec.EnableServiceLinks = new(false)
	spec.RuntimeClassName = new(nvidiaRuntimeClass)
	spec.TerminationGracePeriodSeconds = new(strataStopSecond)
	if spec.SecurityContext == nil {
		spec.SecurityContext = &corev1.PodSecurityContext{}
	}
	spec.SecurityContext.SeccompProfile = &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}
	spec.Volumes = []corev1.Volume{
		{Name: modelCacheVolumeName, VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim},
		}},
		{Name: strataShmVolume, VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: new(strataShmSize.DeepCopy())},
		}},
	}
	if len(spec.Containers) == 0 {
		spec.Containers = []corev1.Container{{Name: strataContainerName}}
	}
	c := &spec.Containers[0]
	c.Image = run.Image
	c.VolumeMounts = []corev1.VolumeMount{
		{Name: modelCacheVolumeName, MountPath: strataDataPath},
		{Name: strataShmVolume, MountPath: strataShmPath},
	}
	c.Env = []corev1.EnvVar{{Name: strataAPIKeyVar, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: apiKeySecret}, Key: apiKeyDataKey,
	}}}}
	for _, name := range slices.Sorted(maps.Keys(run.Env)) {
		c.Env = append(c.Env, corev1.EnvVar{Name: name, Value: run.Env[name]})
	}
	setContainerPort(c, containerPort)
	setContainerResources(c, sizing, run.Parameters[cpuRequestParam])
	setStrataSecurityContext(c)
	setStrataMTP(spec, run, sizing)
	c.Command = nil
	if run.Env[strataParallelVar] != "" {
		c.Command = strataCommand(strataScript, "serve")
		if run.Env[strataBudgetVar] != "" {
			c.Command = strataCommand(strataBudgetScript, "serve")
		}
	}
	// It listens once the model is loaded, so /health is refused until then, and the pod
	// exits by itself when its server is gone.
	setHealthProbe(c)
	c.ReadinessProbe.TimeoutSeconds = strataProbeSeconds // the engine takes every CPU
	if c.LivenessProbe == nil {
		c.LivenessProbe = &corev1.Probe{}
	}
	c.LivenessProbe.Exec = &corev1.ExecAction{Command: []string{strataPython, "-c", strataEngineAlive}}
	c.LivenessProbe.TimeoutSeconds = 2 * strataProbeSeconds
	c.LivenessProbe.PeriodSeconds = 60
	c.LivenessProbe.FailureThreshold = strataDeadMinutes
}

// strataEngineAlive fails when the server says its engine is gone, which /health answers
// 200 to. The next request starts the engine again, so that is no reason to send it none:
// it is one to restart the pod, once it has lasted longer than a load. A server that does
// not answer is loading, or the image's to deal with.
var strataEngineAlive = fmt.Sprintf(`import json, sys, urllib.request
try:
    with urllib.request.urlopen("http://127.0.0.1:%d/health", timeout=%d) as r:
        loaded = json.load(r).get("loaded")
except Exception:
    sys.exit(0)
sys.exit(loaded is False)
`, containerPort, strataProbeSeconds)

// checkStrataVolume refuses a claim that is not this instance's alone, before anything is
// written.
func (p *Provider) checkStrataVolume(ctx context.Context, svc *servicesv1beta1.HearthService, claim string) (*provider.Result, error) {
	refuse := func(format string, a ...any) (*provider.Result, error) {
		return &provider.Result{
			Reason:  reasonVolumeNotDedicated,
			Message: fmt.Sprintf("PersistentVolumeClaim %q ", claim) + fmt.Sprintf(format, a...),
		}, nil
	}
	var pvc corev1.PersistentVolumeClaim
	if err := p.apiReader.Get(ctx, client.ObjectKey{Namespace: svc.Namespace, Name: claim}, &pvc); err != nil {
		return nil, fmt.Errorf("reading PersistentVolumeClaim %s/%s: %w", svc.Namespace, claim, err)
	}
	if pvc.Annotations[strataVolumeAnnotation] != svc.Name {
		// Says what to do: nothing else shows, the Deployment is left as it was.
		return refuse("is not given to this instance, which Strata would overwrite it as root for: "+
			"if it is meant to, its owner gives it with kubectl annotate pvc %s -n %s %s=%s",
			claim, svc.Namespace, strataVolumeAnnotation, svc.Name)
	}
	var services servicesv1beta1.HearthServiceList
	if err := p.client.List(ctx, &services, client.InNamespace(svc.Namespace)); err != nil {
		return nil, fmt.Errorf("listing instances: %w", err)
	}
	for i := range services.Items {
		o := &services.Items[i]
		params := provider.Params(o.Spec.Parameters)
		if o.Name == svc.Name || o.Spec.Type != p.Type() {
			continue
		}
		used := resolveModelCache(params)
		if params[placementParam] != "" {
			used = placedCacheName(o.Name)
		}
		if used == claim {
			return refuse("is HearthService %s's too", o.Name)
		}
	}
	var pods corev1.PodList
	if err := p.client.List(ctx, &pods, client.InNamespace(svc.Namespace)); err != nil {
		return nil, fmt.Errorf("listing pods: %w", err)
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.Labels["app"] == svc.Name || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, v := range pod.Spec.Volumes {
			if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claim {
				return refuse("is used by pod %s", pod.Name)
			}
		}
	}
	return nil, nil
}

// engineChanged refuses to turn an instance of one engine into the other's: the pod, the
// volume and the settings to return to are all the first one's.
func (p *Provider) engineChanged(ctx context.Context, svc *servicesv1beta1.HearthService, m model) (*provider.Result, error) {
	strata, other := m.Strata != nil, strataContainerName
	if strata {
		other = containerName
	}
	changed := false
	if ro := svc.Status.Rollout; ro != nil && ro.LastGood != nil {
		changed = (len(ro.LastGood.Env) > 0) != strata
	}
	var d appsv1.Deployment
	if err := p.client.Get(ctx, client.ObjectKeyFromObject(svc), &d); client.IgnoreNotFound(err) != nil {
		return nil, fmt.Errorf("reading Deployment %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	for i := range d.Spec.Template.Spec.Containers {
		changed = changed || d.Spec.Template.Spec.Containers[i].Name == other
	}
	if !changed {
		return nil, nil
	}
	return &provider.Result{
		Reason: reasonEngineChange,
		Message: "the model runs on another engine than this instance, which is left as it is: " +
			"choose a model of its engine, or delete it and create another",
	}, nil
}

// cardFree refuses an instance whose card another pod holds, or waits for. Its pod would
// wait, and take the card from the other the day that one restarts.
func (p *Provider) cardFree(ctx context.Context, svc *servicesv1beta1.HearthService) error {
	var nodes corev1.NodeList
	if err := p.client.List(ctx, &nodes, client.MatchingLabels{serviceClassLabel: string(svc.Spec.ServiceClass)}); err != nil {
		return fmt.Errorf("listing nodes: %w", err)
	}
	var pods corev1.PodList
	if err := p.listPods(ctx, &pods, unfinishedPods); err != nil {
		return fmt.Errorf("listing pods: %w", err)
	}
	var holders []string
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if n.Spec.Unschedulable {
			continue
		}
		free := n.Status.Allocatable[gpuResource].DeepCopy()
		for j := range pods.Items {
			pod := &pods.Items[j]
			here := pod.Spec.NodeName == n.Name
			if pod.Spec.NodeName == "" {
				// A server that restarts has no node yet, and may be given this one.
				here = labels.SelectorFromSet(pod.Spec.NodeSelector).Matches(labels.Set(n.Labels))
			}
			if !here || (pod.Namespace == svc.Namespace && pod.Labels["app"] == svc.Name) {
				continue
			}
			for k := range pod.Spec.Containers {
				if q, ok := pod.Spec.Containers[k].Resources.Limits[gpuResource]; ok {
					free.Sub(q)
					holders = append(holders, pod.Namespace+"/"+pod.Name)
				}
			}
		}
		if free.Sign() > 0 {
			return nil
		}
	}
	if len(holders) == 0 {
		return fmt.Errorf("no node of service class %s has a card", svc.Spec.ServiceClass)
	}
	return fmt.Errorf("no card is free on a node of service class %s: stop %s first", svc.Spec.ServiceClass, strings.Join(holders, ", "))
}

// askDecision has a decision model answer one question, which is all /v1/systemone asks of it.
func askDecision(ctx context.Context, ip, apiKey string) error {
	return ask(ctx, ip, apiKey, "/v1/systemone",
		`{"state":"Hello","questions":{"q":{"type":"noul","instructions":"Is this a greeting?"}}}`)
}

// askStrata has Strata complete one token: it has no /completion.
func askStrata(ctx context.Context, ip, apiKey string) error {
	return ask(ctx, ip, apiKey, "/v1/chat/completions", `{"messages":[{"role":"user","content":"Hello"}],"max_tokens":1}`)
}
