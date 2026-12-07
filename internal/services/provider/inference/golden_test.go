package inference

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// testdata/llama-cpp.golden is what llama.cpp instances rendered before there was a
// second engine. A difference restarts every one of them, or asks an adopted one's owner
// to approve a change nobody made. UPDATE_GOLDEN=1 rewrites it, for a change that is meant to.
func TestLlamaCppInstancesRenderAsTheyDid(t *testing.T) {
	var out bytes.Buffer
	dump := func(title string, o any) {
		raw, err := yaml.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "# %s\n%s", title, raw)
	}
	get := func(c client.Client, o client.Object, name, namespace string) {
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: name}, o); err != nil {
			t.Fatal(err)
		}
	}

	own := newRollout(t, true)
	own.svc.Spec.ServiceClass = "HIGH"
	own.reconcile(rolloutInProgressReason)
	d := own.deployment()
	delete(d.Spec.Template.Annotations, apiKeyDigestAnnotation) // a random key's
	dump("own Deployment", d)
	var service corev1.Service
	get(own.c, &service, own.svc.Name, own.svc.Namespace)
	dump("own Service", service)
	ro := own.svc.Status.Rollout
	ro.Trying.Since = metav1.Time{}
	dump("own rollout, trying", ro)
	own.ready(1)
	own.reconcile("Provisioned")
	dump("own rollout, served", own.svc.Status.Rollout)

	placed := newPlacement(t)
	placed.reconcile(rolloutInProgressReason)
	d = placed.deployment()
	delete(d.Spec.Template.Annotations, apiKeyDigestAnnotation)
	dump("placed Deployment", d)

	adopted := newRollout(t, false)
	adopted.ready(1)
	before := adopted.deployment()
	adopted.reconcile("Adopted")
	adopted.wantWrites()
	if after := adopted.deployment(); after.ResourceVersion != before.ResourceVersion {
		t.Fatal("adopting wrote the Deployment")
	}
	dump("adopted rollout", adopted.svc.Status.Rollout)
	adopted.svc.Spec.Parameters[threadsParam] = "7"
	adopted.reconcile("TemplateDiffers")
	dump("adopted change to approve", adopted.svc.Status.Rollout.Pending)

	const path = "testdata/llama-cpp.golden"
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, out.Bytes()) {
		t.Fatalf("llama.cpp instances changed; %s has what they were:\n%s", path, out.Bytes())
	}
}

const rolloutInProgressReason = "RolloutInProgress"
