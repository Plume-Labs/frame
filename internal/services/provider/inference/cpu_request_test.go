package inference

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// requestCycle sets parameters.cpuRequest and removes it again. Only the CPU request of
// each container moves, and removing it gives back the very pod there was before.
func requestCycle(t *testing.T, p *Provider, svc *servicesv1beta1.HearthService,
	template func() corev1.PodSpec, request, defaultRequest string) {
	t.Helper()
	pass := func() {
		t.Helper()
		if _, err := p.Reconcile(context.Background(), svc); err != nil {
			t.Fatal(err)
		}
	}
	containers := func(s *corev1.PodSpec) []*corev1.Container {
		out := make([]*corev1.Container, 0, len(s.InitContainers)+len(s.Containers))
		for i := range s.InitContainers {
			out = append(out, &s.InitContainers[i])
		}
		for i := range s.Containers {
			out = append(out, &s.Containers[i])
		}
		return out
	}

	before := template()
	for _, c := range containers(&before) {
		want := c.Resources.Limits[corev1.ResourceCPU]
		if defaultRequest != "" {
			want = resource.MustParse(defaultRequest)
		}
		if got := c.Resources.Requests[corev1.ResourceCPU]; got.Cmp(want) != 0 {
			t.Fatalf("%s asks %s without the parameter, want %s", c.Name, got.String(), want.String())
		}
	}

	svc.Spec.Parameters[cpuRequestParam] = hearthrackv1beta1.ParameterValue(request)
	pass()
	set := template()
	for i, c := range containers(&set) {
		if got := c.Resources.Requests[corev1.ResourceCPU]; got.Cmp(resource.MustParse(request)) != 0 {
			t.Fatalf("%s asks %s, want %s", c.Name, got.String(), request)
		}
		c.Resources.Requests[corev1.ResourceCPU] = containers(&before)[i].Resources.Requests[corev1.ResourceCPU]
	}
	if !equality.Semantic.DeepEqual(set, before) {
		t.Fatalf("more than the CPU request changed:\n%+v\n%+v", set, before)
	}

	delete(svc.Spec.Parameters, cpuRequestParam)
	pass()
	if after := template(); !equality.Semantic.DeepEqual(after, before) {
		t.Fatalf("removing the parameter did not give back the pod:\n%+v\n%+v", after, before)
	}
}

func TestCPURequestOnLlamaCpp(t *testing.T) {
	r := newRollout(t, true)
	r.reconcile(rolloutInProgressReason)
	r.ready(1)
	r.reconcile("Provisioned")
	requestCycle(t, r.p, r.svc, func() corev1.PodSpec { return r.deployment().Spec.Template.Spec }, "1500m", "")
}

func TestCPURequestOnStrata(t *testing.T) {
	a := newStrata(t)
	a.editModel(tuneStrata) // with its init container, whose request counts as much as the server's
	a.reconcile(rolloutInProgressReason)
	if len(a.deployment().Spec.Template.Spec.InitContainers) == 0 {
		t.Fatal("no init container to check")
	}
	requestCycle(t, a.p, a.svc, func() corev1.PodSpec { return a.deployment().Spec.Template.Spec }, "3", "")
}

func TestCPURequestOnACPUModel(t *testing.T) {
	a := newPlacement(t)
	a.reconcile(rolloutInProgressReason)
	requestCycle(t, a.p, a.svc, func() corev1.PodSpec { return a.deployment().Spec.Template.Spec }, "2", cpuRequest)
}

func TestCPURequestIsRefusedWhenThePodCannotHaveIt(t *testing.T) {
	a := newPlacement(t) // a limit of 4
	params := provider.Params(a.svc.Spec.Parameters)
	for _, ok := range []string{"4", "4000m", "0.5", "1m"} {
		params[cpuRequestParam] = ok
		if _, err := a.p.Size(params); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for asked, why := range map[string]string{
		"0": "not a positive", "0m": "not a positive", "two": "not a positive",
		"5": "over the pod's CPU limit of 4", "4001m": "over the pod's CPU limit of 4",
	} {
		params[cpuRequestParam] = asked
		_, err := a.p.Size(params)
		wantRefusal(t, err, why)
	}

	adopted := newRollout(t, false)
	params = provider.Params(adopted.svc.Spec.Parameters)
	params[cpuRequestParam] = "1"
	_, err := adopted.p.Size(params)
	wantRefusal(t, err, "an adopted one keeps its resources")
}

func TestCPURequestChangeIsNamedAndTried(t *testing.T) {
	plain := settings{Image: "i", CPU: "4", Memory: "1Gi", Parameters: map[string]string{"model": "m"}}
	lower := plain
	lower.Parameters = map[string]string{"model": "m", cpuRequestParam: "1"}
	// Without it, the fingerprints stored before it existed, of both engines, still match.
	strata := plain
	strata.Env = map[string]string{"PARALLEL": "2"}
	if fingerprint("u", &plain) != shortHash("%q %q %q %q %q", "u", plain.Image, plain.Args, plain.CPU, plain.Memory) ||
		fingerprint("u", &strata) != shortHash("%q %q %q %q %q", "u", strata.Image, strata.CPU, strata.Memory, strata.Env) {
		t.Fatal("the parameter's absence moved a stored fingerprint")
	}
	if fingerprint("u", &plain) == fingerprint("u", &lower) {
		t.Fatal("a new request would restart the pod without a trial")
	}
	if got := changesBetween(&plain, &lower); !slices.Contains(got, "cpu request: default, the model says 1") {
		t.Fatalf("changes %q", got)
	}
}

// A catalog edit that lowers threads under an admitted request stops neither the passes
// nor the trial: the pod asks for its limit, and the status says so.
func TestCPURequestOverALoweredLimitIsHeldAtIt(t *testing.T) {
	a := newStrata(t)
	a.svc.Spec.Parameters[cpuRequestParam] = "3"
	a.reconcile(rolloutInProgressReason)
	a.editModel(func(m *servicesv1beta1.InferenceModelSpec) { m.Threads = 2 })
	got, err := a.p.Reconcile(context.Background(), a.svc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Message, "asks for the limit") {
		t.Errorf("message %q", got.Message)
	}
	r := a.deployment().Spec.Template.Spec.Containers[0].Resources
	if r.Limits.Cpu().String() != "2" || r.Requests.Cpu().Cmp(*r.Limits.Cpu()) != 0 {
		t.Fatalf("asks %s of %s", r.Requests.Cpu(), r.Limits.Cpu())
	}
	if a.svc.Status.Rollout == nil || a.svc.Status.Rollout.Trying == nil {
		t.Fatal("the trial is no longer followed")
	}
	// Admission still refuses it.
	if _, err := a.p.Size(provider.Params(a.svc.Spec.Parameters)); err == nil {
		t.Fatal("a request over the limit was admitted")
	}
}

// A new request that does not start is undone with the settings it came with.
func TestARolledBackRequestIsTheOneThatWorked(t *testing.T) {
	r := newRollout(t, true)
	r.reconcile(rolloutInProgressReason)
	r.ready(1)
	r.reconcile("Provisioned")
	cpu := func() (request, limit resource.Quantity) {
		res := r.deployment().Spec.Template.Spec.Containers[0].Resources
		return *res.Requests.Cpu(), *res.Limits.Cpu()
	}
	r.svc.Spec.Parameters[cpuRequestParam] = "1500m"
	r.answer = errors.New("no answer")
	r.reconcile(reasonTrying)
	if request, _ := cpu(); request.String() != "1500m" {
		t.Fatalf("on trial, asks %s", request.String())
	}
	r.age(31 * time.Minute)
	r.bumpGeneration()
	r.reconcile("RollingBack")
	r.reconcile("RolledBack")
	if request, limit := cpu(); request.Cmp(limit) != 0 {
		t.Fatalf("rolled back, asks %s of %s", request.String(), limit.String())
	}
}
