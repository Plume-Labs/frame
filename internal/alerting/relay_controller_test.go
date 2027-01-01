package alerting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// tenant records what it received and answers with the next scripted code.
type tenant struct {
	mu       sync.Mutex
	codes    []int
	received []string // alert statuses, in order
	srv      *httptest.Server
}

func newTenant(codes ...int) *tenant {
	tn := &tenant{codes: codes}
	tn.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p Payload
		_ = json.NewDecoder(r.Body).Decode(&p)
		tn.mu.Lock()
		defer tn.mu.Unlock()
		tn.received = append(tn.received, p.Alerts[0].Status)
		code := 200
		if len(tn.codes) > 0 {
			code, tn.codes = tn.codes[0], tn.codes[1:]
		}
		w.WriteHeader(code)
	}))
	return tn
}

func subscription(name, url string, f hearthrackv1beta1.AlertFilter) *hearthrackv1beta1.HearthAlertSubscription {
	return &hearthrackv1beta1.HearthAlertSubscription{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Generation: 1},
		Spec: hearthrackv1beta1.HearthAlertSubscriptionSpec{
			URL: url, TokenSecretRef: hearthrackv1beta1.AlertTokenRef{Name: name + "-token", Key: "token"}, Filter: f,
		},
	}
}

func subToken(name string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-token", Namespace: ns,
		Labels: map[string]string{AlertTokenLabel: "true"}},
		Data: map[string][]byte{"token": []byte("tok")}}
}

func storedAlert(state string, endsAt *metav1.Time) *hearthrackv1beta1.HearthAlert {
	return &hearthrackv1beta1.HearthAlert{
		ObjectMeta: metav1.ObjectMeta{Name: "fa-ab12", Namespace: ns},
		Spec: hearthrackv1beta1.HearthAlertSpec{Fingerprint: "ab12", AlertName: "KubeCPUOvercommit", Severity: "warning",
			StartsAt: metav1.NewTime(time.Date(2026, 9, 15, 11, 0, 0, 0, time.UTC)), EndsAt: endsAt},
		Status: hearthrackv1beta1.HearthAlertStatus{State: state},
	}
}

func newRelay(t *testing.T, objs ...client.Object) (*RelayReconciler, client.Client, *clock) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithStatusSubresource(&hearthrackv1beta1.HearthAlert{}, &hearthrackv1beta1.HearthAlertSubscription{}).
		WithObjects(objs...).Build()
	ck := &clock{t: time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)}
	return &RelayReconciler{Client: c, TokenReader: c, Namespace: ns, Sender: NewSender(),
		Retention: 14 * 24 * time.Hour, Now: ck.now}, c, ck
}

func reconcileAlert(t *testing.T, r *RelayReconciler) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "fa-ab12"}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func getAlert(t *testing.T, c client.Client) *hearthrackv1beta1.HearthAlert {
	t.Helper()
	var fa hearthrackv1beta1.HearthAlert
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "fa-ab12"}, &fa); err != nil {
		t.Fatal(err)
	}
	return &fa
}

// delivery returns fa's delivery record for the "acme" subscription, the
// one every test in this file subscribes.
func delivery(fa *hearthrackv1beta1.HearthAlert) *hearthrackv1beta1.AlertDelivery {
	for i := range fa.Status.Deliveries {
		if fa.Status.Deliveries[i].Subscription == "acme" {
			return &fa.Status.Deliveries[i]
		}
	}
	return nil
}

func TestRelayDeliversAFiringAlertOnce(t *testing.T) {
	tn := newTenant()
	defer tn.srv.Close()
	r, c, _ := newRelay(t, storedAlert("Firing", nil), subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{}), subToken("acme"))

	reconcileAlert(t, r)
	reconcileAlert(t, r)

	if len(tn.received) != 1 || tn.received[0] != "firing" {
		t.Fatalf("tenant received %v", tn.received)
	}
	d := delivery(getAlert(t, c))
	if d == nil || d.DeliveredState != "Firing" || d.Attempts != 0 || d.LastDeliveredAt == nil {
		t.Fatalf("delivery: %+v", d)
	}
}

func TestRelaySendsFiringThenResolvedForAnAlertNeverDelivered(t *testing.T) {
	tn := newTenant()
	defer tn.srv.Close()
	end := metav1.NewTime(time.Date(2026, 9, 15, 11, 30, 0, 0, time.UTC))
	fa := storedAlert("Resolved", &end)
	fa.CreationTimestamp = metav1.NewTime(time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC))
	// A pre-existing subscription: it was there before the alert ever fired,
	// so it must still get the firing-then-resolved replay.
	sub := subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{})
	sub.CreationTimestamp = metav1.NewTime(time.Date(2026, 9, 15, 9, 0, 0, 0, time.UTC))
	r, c, _ := newRelay(t, fa, sub, subToken("acme"))

	reconcileAlert(t, r)

	if len(tn.received) != 2 || tn.received[0] != "firing" || tn.received[1] != "resolved" {
		t.Fatalf("tenant received %v, want [firing resolved]", tn.received)
	}
	if d := delivery(getAlert(t, c)); d.DeliveredState != "Resolved" {
		t.Fatalf("delivery: %+v", d)
	}
}

// Spec §5.3: a subscription created after an alert already resolved must not
// see a firing incident it never subscribed to.
func TestRelayDoesNotReplayResolvedAlertsToANewSubscription(t *testing.T) {
	tn := newTenant()
	defer tn.srv.Close()
	end := metav1.NewTime(time.Date(2026, 9, 15, 11, 30, 0, 0, time.UTC))
	fa := storedAlert("Resolved", &end)
	fa.CreationTimestamp = metav1.NewTime(time.Date(2026, 9, 15, 11, 0, 0, 0, time.UTC))
	sub := subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{})
	sub.CreationTimestamp = metav1.NewTime(time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC))
	r, c, _ := newRelay(t, fa, sub, subToken("acme"))

	reconcileAlert(t, r)

	if len(tn.received) != 0 {
		t.Fatalf("tenant received %v, want nothing", tn.received)
	}
	if d := delivery(getAlert(t, c)); d == nil || d.DeliveredState != "Resolved" || d.LastDeliveredAt != nil {
		t.Fatalf("delivery: %+v", d)
	}
}

func TestRelayRetriesA5xxWithBackoffThenDelivers(t *testing.T) {
	tn := newTenant(503)
	defer tn.srv.Close()
	r, c, ck := newRelay(t, storedAlert("Firing", nil), subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{}), subToken("acme"))

	res := reconcileAlert(t, r)
	d := delivery(getAlert(t, c))
	if d.Attempts != 1 || d.DeliveredState != "" || d.LastError == "" || res.RequeueAfter != 5*time.Second {
		t.Fatalf("after 503: %+v requeue=%v", d, res.RequeueAfter)
	}

	ck.t = ck.t.Add(2 * time.Second)
	reconcileAlert(t, r)
	if len(tn.received) != 1 {
		t.Fatalf("retried before backoff elapsed: %v", tn.received)
	}

	ck.t = ck.t.Add(4 * time.Second)
	reconcileAlert(t, r)
	if d := delivery(getAlert(t, c)); d.DeliveredState != "Firing" || d.Attempts != 0 {
		t.Fatalf("not delivered after backoff: %+v", d)
	}
}

func TestRelayStopsOnAPermanentFailureUntilTheSubscriptionChanges(t *testing.T) {
	tn := newTenant(401)
	defer tn.srv.Close()
	sub := subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{})
	r, c, ck := newRelay(t, storedAlert("Firing", nil), sub, subToken("acme"))

	reconcileAlert(t, r)
	ck.t = ck.t.Add(time.Hour)
	reconcileAlert(t, r)
	if len(tn.received) != 1 {
		t.Fatalf("401 retried: %v", tn.received)
	}
	if d := delivery(getAlert(t, c)); !d.PermanentFailure {
		t.Fatalf("not marked permanent: %+v", d)
	}

	var s hearthrackv1beta1.HearthAlertSubscription
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "acme"}, &s)
	s.Generation = 2 // the fake client does not bump generation; the token was fixed
	_ = c.Update(context.Background(), &s)
	reconcileAlert(t, r)
	if len(tn.received) != 2 {
		t.Fatalf("generation change did not lift the failure: %v", tn.received)
	}
}

func TestRelayLiftsAPermanentFailureWhenTheAlertChangesState(t *testing.T) {
	tn := newTenant(401)
	defer tn.srv.Close()
	sub := subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{})
	r, c, ck := newRelay(t, storedAlert("Firing", nil), sub, subToken("acme"))

	reconcileAlert(t, r)
	if d := delivery(getAlert(t, c)); !d.PermanentFailure || d.FailedState != "Firing" {
		t.Fatalf("not marked permanent for Firing: %+v", d)
	}

	var fa hearthrackv1beta1.HearthAlert
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "fa-ab12"}, &fa)
	end := metav1.NewTime(ck.t)
	fa.Spec.EndsAt = &end
	_ = c.Update(context.Background(), &fa)
	fa.Status.State = hearthrackv1beta1.AlertStateResolved
	_ = c.Status().Update(context.Background(), &fa)

	reconcileAlert(t, r)
	if d := delivery(getAlert(t, c)); d.PermanentFailure || d.DeliveredState != "Resolved" {
		t.Fatalf("permanent failure not lifted on state change: %+v", d)
	}
	if got := tn.received[len(tn.received)-1]; got != "resolved" {
		t.Fatalf("tenant did not get resolved after the lift: %v", tn.received)
	}
}

func TestRelayHoldsDeliveriesWhilePaused(t *testing.T) {
	tn := newTenant()
	defer tn.srv.Close()
	sub := subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{})
	sub.Spec.Paused = true
	r, c, _ := newRelay(t, storedAlert("Firing", nil), sub, subToken("acme"))
	reconcileAlert(t, r)
	if len(tn.received) != 0 {
		t.Fatal("paused subscription received an alert")
	}
	if d := delivery(getAlert(t, c)); d == nil || d.DeliveredState != "" {
		t.Fatalf("paused delivery must stay pending: %+v", d)
	}
}

func TestRelayDropsEntriesForDeletedOrNonMatchingSubscriptions(t *testing.T) {
	fa := storedAlert("Firing", nil)
	fa.Status.Deliveries = []hearthrackv1beta1.AlertDelivery{{Subscription: "gone", DeliveredState: "Firing"}, {Subscription: "strict"}}
	strict := subscription("strict", "http://unused.invalid", hearthrackv1beta1.AlertFilter{Severities: []string{"critical"}})
	r, c, _ := newRelay(t, fa, strict, subToken("strict"))
	reconcileAlert(t, r)
	if got := getAlert(t, c).Status.Deliveries; len(got) != 0 {
		t.Fatalf("stale entries kept: %+v", got)
	}
}

func TestRelayPurgesOnlyDeliveredAlertsPastRetention(t *testing.T) {
	end := metav1.NewTime(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC))
	pending := storedAlert("Resolved", &end)
	pending.Status.Deliveries = []hearthrackv1beta1.AlertDelivery{{Subscription: "acme", DeliveredState: "Firing", Attempts: 3,
		LastAttemptAt: &metav1.Time{Time: time.Date(2026, 9, 15, 11, 59, 59, 0, time.UTC)}}}
	sub := subscription("acme", "http://unreachable.invalid:1", hearthrackv1beta1.AlertFilter{})
	r, c, _ := newRelay(t, pending, sub, subToken("acme"))

	reconcileAlert(t, r)
	getAlert(t, c) // still there: resolution not delivered yet

	var fa hearthrackv1beta1.HearthAlert
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "fa-ab12"}, &fa)
	fa.Status.Deliveries[0].DeliveredState = "Resolved"
	_ = c.Status().Update(context.Background(), &fa)
	reconcileAlert(t, r)
	err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "fa-ab12"}, &fa)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("delivered alert past retention not purged: %v", err)
	}
}

// I1: a hearthrack-admin has no Secret access, but could still create a
// subscription pointing tokenSecretRef at a Secret it does not own (e.g. the
// receiver's own token). Without the label check, the relay would send that
// value as a Bearer token to the subscription's URL: Secret exfiltration.
func TestRelayRefusesAnUnlabelledTokenSecretAndRecordsAPermanentFailure(t *testing.T) {
	tn := newTenant()
	defer tn.srv.Close()
	unlabelled := subToken("acme")
	unlabelled.Labels = nil
	r, c, _ := newRelay(t, storedAlert("Firing", nil), subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{}), unlabelled)

	reconcileAlert(t, r)

	if len(tn.received) != 0 {
		t.Fatalf("tenant received %v, want nothing", tn.received)
	}
	want := "token Secret acme-token is not labelled " + AlertTokenLabel + "=true"
	d := delivery(getAlert(t, c))
	if d == nil || !d.PermanentFailure || d.LastError != want {
		t.Fatalf("delivery: %+v, want PermanentFailure with lastError %q", d, want)
	}
}

// Spec §5.3: a subscription whose filter does not match must not replay a
// resolved alert once the filter widens. The non-matching pass while the
// alert is Resolved must record an Excluded entry so a later widen sees it
// already "delivered" and sends nothing.
func TestRelayDoesNotReplayResolvedAlertsWhenAFilterWidens(t *testing.T) {
	tn := newTenant()
	defer tn.srv.Close()
	fa := storedAlert("Firing", nil)
	fa.CreationTimestamp = metav1.NewTime(time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC))
	sub := subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{Severities: []string{"critical"}})
	sub.CreationTimestamp = metav1.NewTime(time.Date(2026, 9, 15, 9, 0, 0, 0, time.UTC))
	r, c, ck := newRelay(t, fa, sub, subToken("acme"))

	// Warning alert, Firing, filter wants only critical: no entry, nothing sent.
	reconcileAlert(t, r)
	if len(tn.received) != 0 {
		t.Fatalf("tenant received %v while firing and excluded, want nothing", tn.received)
	}
	if d := delivery(getAlert(t, c)); d != nil {
		t.Fatalf("delivery created for a non-matching firing alert: %+v", d)
	}

	// Alert resolves while still excluded: Excluded record, nothing sent.
	ck.t = ck.t.Add(time.Minute)
	var got hearthrackv1beta1.HearthAlert
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "fa-ab12"}, &got); err != nil {
		t.Fatal(err)
	}
	end := metav1.NewTime(ck.t)
	got.Spec.EndsAt = &end
	if err := c.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	got.Status.State = hearthrackv1beta1.AlertStateResolved
	if err := c.Status().Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	reconcileAlert(t, r)
	if len(tn.received) != 0 {
		t.Fatalf("tenant received %v on resolution while excluded, want nothing", tn.received)
	}
	d := delivery(getAlert(t, c))
	if d == nil || !d.Excluded || d.DeliveredState != "Resolved" {
		t.Fatalf("delivery: %+v, want Excluded Resolved", d)
	}

	// Filter widens to include warning: the resolved incident must not replay.
	var s hearthrackv1beta1.HearthAlertSubscription
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "acme"}, &s); err != nil {
		t.Fatal(err)
	}
	s.Spec.Filter.Severities = append(s.Spec.Filter.Severities, "warning")
	s.Generation = 2 // the fake client does not bump generation
	if err := c.Update(context.Background(), &s); err != nil {
		t.Fatal(err)
	}
	reconcileAlert(t, r)
	if len(tn.received) != 0 {
		t.Fatalf("tenant received %v after the filter widened, want nothing", tn.received)
	}
}

// Spec §5.3: widening a filter onto an alert that is still Firing (not
// excluded yet, since it never resolved) must deliver the firing normally.
func TestRelaySendsFiringWhenAFilterWidensOnAnActiveAlert(t *testing.T) {
	tn := newTenant()
	defer tn.srv.Close()
	fa := storedAlert("Firing", nil)
	fa.CreationTimestamp = metav1.NewTime(time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC))
	sub := subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{Severities: []string{"critical"}})
	sub.CreationTimestamp = metav1.NewTime(time.Date(2026, 9, 15, 9, 0, 0, 0, time.UTC))
	r, c, _ := newRelay(t, fa, sub, subToken("acme"))

	reconcileAlert(t, r)
	if len(tn.received) != 0 {
		t.Fatalf("tenant received %v before the filter widened, want nothing", tn.received)
	}

	var s hearthrackv1beta1.HearthAlertSubscription
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "acme"}, &s); err != nil {
		t.Fatal(err)
	}
	s.Spec.Filter.Severities = append(s.Spec.Filter.Severities, "warning")
	s.Generation = 2
	if err := c.Update(context.Background(), &s); err != nil {
		t.Fatal(err)
	}
	reconcileAlert(t, r)
	if len(tn.received) != 1 || tn.received[0] != "firing" {
		t.Fatalf("tenant received %v after the filter widened on an active alert, want [firing]", tn.received)
	}
	if d := delivery(getAlert(t, c)); d == nil || d.DeliveredState != "Firing" || d.Excluded {
		t.Fatalf("delivery: %+v", d)
	}
}

// Spec §5.3: an alert that leaves a subscription's filter after being
// delivered Firing must still be resolved for that subscription — the
// tenant already has the incident open.
func TestRelayStillResolvesAnAlertThatLeftTheFilter(t *testing.T) {
	tn := newTenant()
	defer tn.srv.Close()
	r, c, ck := newRelay(t, storedAlert("Firing", nil), subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{}), subToken("acme"))

	reconcileAlert(t, r)
	if len(tn.received) != 1 || tn.received[0] != "firing" {
		t.Fatalf("tenant received %v, want [firing]", tn.received)
	}

	var s hearthrackv1beta1.HearthAlertSubscription
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "acme"}, &s); err != nil {
		t.Fatal(err)
	}
	s.Spec.Filter.Severities = []string{"critical"} // narrows: alert severity is "warning"
	s.Generation = 2
	if err := c.Update(context.Background(), &s); err != nil {
		t.Fatal(err)
	}

	ck.t = ck.t.Add(time.Minute)
	var got hearthrackv1beta1.HearthAlert
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "fa-ab12"}, &got); err != nil {
		t.Fatal(err)
	}
	end := metav1.NewTime(ck.t)
	got.Spec.EndsAt = &end
	if err := c.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	got.Status.State = hearthrackv1beta1.AlertStateResolved
	if err := c.Status().Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}

	reconcileAlert(t, r)
	if len(tn.received) != 2 || tn.received[1] != "resolved" {
		t.Fatalf("tenant received %v, want [firing resolved]", tn.received)
	}
	if d := delivery(getAlert(t, c)); d == nil || d.DeliveredState != "Resolved" || d.Excluded {
		t.Fatalf("delivery: %+v", d)
	}
}

// Re-review of d14e418 (Minor #2): once the resolution-only path (still
// mid-incident, filter no longer matches) genuinely delivers Resolved, that
// entry is a real delivery. The next reconcile must not relabel it Excluded
// nor write the status again.
func TestRelayKeepsAGenuinelyResolvedEntryUnchangedOnASecondReconcile(t *testing.T) {
	tn := newTenant()
	defer tn.srv.Close()
	fa := storedAlert("Firing", nil)
	sub := subscription("acme", tn.srv.URL, hearthrackv1beta1.AlertFilter{})
	writes := 0
	funcs := interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, subr string, obj client.Object, p client.Patch, o ...client.SubResourcePatchOption) error {
			writes++
			return c.SubResource(subr).Patch(ctx, obj, p, o...)
		},
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithStatusSubresource(&hearthrackv1beta1.HearthAlert{}, &hearthrackv1beta1.HearthAlertSubscription{}).
		WithObjects(fa, sub, subToken("acme")).WithInterceptorFuncs(funcs).Build()
	ck := &clock{t: time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)}
	r := &RelayReconciler{Client: c, TokenReader: c, Namespace: ns, Sender: NewSender(), Retention: 14 * 24 * time.Hour, Now: ck.now}

	reconcileAlert(t, r) // matching, Firing delivered
	if len(tn.received) != 1 || tn.received[0] != "firing" {
		t.Fatalf("tenant received %v, want [firing]", tn.received)
	}

	// Narrow the filter, then resolve: the resolution-only path still
	// drives this subscription (it already has the incident open).
	var s hearthrackv1beta1.HearthAlertSubscription
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "acme"}, &s); err != nil {
		t.Fatal(err)
	}
	s.Spec.Filter.Severities = []string{"critical"}
	s.Generation = 2
	if err := c.Update(context.Background(), &s); err != nil {
		t.Fatal(err)
	}
	var got hearthrackv1beta1.HearthAlert
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "fa-ab12"}, &got); err != nil {
		t.Fatal(err)
	}
	end := metav1.NewTime(ck.t)
	got.Spec.EndsAt = &end
	if err := c.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	got.Status.State = hearthrackv1beta1.AlertStateResolved
	if err := c.Status().Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	reconcileAlert(t, r)
	if len(tn.received) != 2 || tn.received[1] != "resolved" {
		t.Fatalf("tenant received %v, want [firing resolved]", tn.received)
	}
	if d := delivery(getAlert(t, c)); d == nil || d.Excluded || d.DeliveredState != "Resolved" {
		t.Fatalf("delivery after the resolution-only delivery: %+v, want DeliveredState=Resolved Excluded=false", d)
	}

	writes = 0
	reconcileAlert(t, r) // second reconcile: same non-matching filter, same Resolved state
	if writes != 0 {
		t.Fatalf("second reconcile wrote the HearthAlert status %d times, want 0", writes)
	}
	if d := delivery(getAlert(t, c)); d == nil || d.Excluded {
		t.Fatalf("genuinely delivered entry relabelled Excluded: %+v", d)
	}
}

// Re-review of d14e418 (Minor #3): a never-delivered entry that becomes
// Excluded must not drag along stale Attempts/LastError/PermanentFailure
// from attempts made while it still matched the filter — none of that
// describes anything the tenant needs to see once it's excluded.
func TestRelayResetsStaleFailureFieldsWhenAnUndeliveredEntryBecomesExcluded(t *testing.T) {
	end := metav1.NewTime(time.Date(2026, 9, 15, 11, 30, 0, 0, time.UTC))
	fa := storedAlert("Resolved", &end)
	fa.Status.Deliveries = []hearthrackv1beta1.AlertDelivery{{
		Subscription: "acme", Attempts: 3, LastError: "HTTP 503",
		LastAttemptAt:    &metav1.Time{Time: time.Date(2026, 9, 15, 11, 45, 0, 0, time.UTC)},
		PermanentFailure: true, FailedState: "Firing", SubscriptionGeneration: 1,
	}}
	// Severities: [critical] does not match storedAlert's "warning".
	sub := subscription("acme", "http://unused.invalid", hearthrackv1beta1.AlertFilter{Severities: []string{"critical"}})
	r, c, _ := newRelay(t, fa, sub, subToken("acme"))

	reconcileAlert(t, r)

	d := delivery(getAlert(t, c))
	if d == nil || !d.Excluded || d.DeliveredState != "Resolved" {
		t.Fatalf("delivery: %+v, want Excluded Resolved", d)
	}
	if d.Attempts != 0 || d.LastError != "" || d.PermanentFailure || d.FailedState != "" ||
		d.LastAttemptAt != nil || d.SubscriptionGeneration != 0 {
		t.Fatalf("stale fields not reset when becoming excluded: %+v", d)
	}
}

// Re-review of d14e418 (Minor #4): an already-excluded entry for a
// subscription whose filter still does not match must not be touched at
// all (not even SubscriptionGeneration) — otherwise every unrelated
// subscription-spec edit forces a HearthAlert status write.
func TestRelayDoesNotTouchAnAlreadyExcludedEntryOnAnUnrelatedGenerationBump(t *testing.T) {
	end := metav1.NewTime(time.Date(2026, 9, 15, 11, 30, 0, 0, time.UTC))
	fa := storedAlert("Resolved", &end)
	fa.Status.Deliveries = []hearthrackv1beta1.AlertDelivery{{Subscription: "acme", Excluded: true, DeliveredState: "Resolved"}}
	sub := subscription("acme", "http://unused.invalid", hearthrackv1beta1.AlertFilter{Severities: []string{"critical"}})
	sub.Generation = 1
	writes := 0
	funcs := interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, subr string, obj client.Object, p client.Patch, o ...client.SubResourcePatchOption) error {
			writes++
			return c.SubResource(subr).Patch(ctx, obj, p, o...)
		},
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithStatusSubresource(&hearthrackv1beta1.HearthAlert{}, &hearthrackv1beta1.HearthAlertSubscription{}).
		WithObjects(fa, sub, subToken("acme")).WithInterceptorFuncs(funcs).Build()
	ck := &clock{t: time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)}
	r := &RelayReconciler{Client: c, TokenReader: c, Namespace: ns, Sender: NewSender(), Retention: 14 * 24 * time.Hour, Now: ck.now}

	// An unrelated subscription-spec edit (e.g. the URL) bumps Generation
	// without changing the filter: still non-matching.
	var s hearthrackv1beta1.HearthAlertSubscription
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "acme"}, &s); err != nil {
		t.Fatal(err)
	}
	s.Generation = 2
	if err := c.Update(context.Background(), &s); err != nil {
		t.Fatal(err)
	}

	reconcileAlert(t, r)
	if writes != 0 {
		t.Fatalf("reconcile wrote the HearthAlert status %d times, want 0", writes)
	}
	if d := delivery(getAlert(t, c)); d == nil || !d.Excluded || d.SubscriptionGeneration != 0 {
		t.Fatalf("already-excluded entry touched: %+v", d)
	}
}

func TestRelayRequeuesAResolvedAlertAtItsPurgeTime(t *testing.T) {
	end := metav1.NewTime(time.Date(2026, 9, 15, 11, 0, 0, 0, time.UTC))
	fa := storedAlert("Resolved", &end)
	fa.Status.Deliveries = []hearthrackv1beta1.AlertDelivery{{Subscription: "acme", DeliveredState: "Resolved"}}
	r, _, _ := newRelay(t, fa, subscription("acme", "http://unused.invalid", hearthrackv1beta1.AlertFilter{}), subToken("acme"))
	res := reconcileAlert(t, r)
	want := end.Add(14 * 24 * time.Hour).Sub(time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC))
	if res.RequeueAfter != want {
		t.Fatalf("requeue %v, want %v", res.RequeueAfter, want)
	}
}
