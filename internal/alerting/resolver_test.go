package alerting

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

var resolverNow = time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)

const (
	gone  = "00000000000000aa"
	still = "00000000000000bb"
)

func openAlert(fingerprint string, unheard time.Duration) *hearthrackv1beta1.HearthAlert {
	at := metav1.NewTime(resolverNow.Add(-unheard))
	return &hearthrackv1beta1.HearthAlert{
		ObjectMeta: metav1.ObjectMeta{Name: AlertObjectName(fingerprint), Namespace: ns},
		Spec:       hearthrackv1beta1.HearthAlertSpec{Fingerprint: fingerprint, AlertName: "A", StartsAt: at},
		Status:     hearthrackv1beta1.HearthAlertStatus{State: hearthrackv1beta1.AlertStateFiring, LastReceivedAt: &at},
	}
}

// answers is what one Alertmanager replica says.
type answers struct {
	alerts string
	code   int
	up     time.Duration
	name   string
	peers  string              // JSON list
	during func(client.Client) // runs while Alertmanager is being asked
}

func listing(state string, fingerprints ...string) string {
	out := make([]string, len(fingerprints))
	for i, f := range fingerprints {
		out[i] = fmt.Sprintf(`{"fingerprint":%q,"startsAt":%q,"status":{"state":%q}}`, f, resolverNow.Format(time.RFC3339), state)
	}
	return "[" + strings.Join(out, ",") + "]"
}

// newResolver asks the replicas given, all on one port as behind a headless Service.
// Each replica's answer may be changed between passes.
func newResolver(t *testing.T, replicas []*answers, objs ...client.Object) (*StaleResolver, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithStatusSubresource(&hearthrackv1beta1.HearthAlert{}).WithObjects(objs...).Build()
	addrs := make([]string, 0, len(replicas))
	port := "0"
	for i, a := range replicas {
		addr := fmt.Sprintf("127.0.0.%d", i+1)
		l, err := net.Listen("tcp", net.JoinHostPort(addr, port))
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ = net.SplitHostPort(l.Addr().String())
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if strings.HasSuffix(req.URL.Path, "/status") {
				peers := a.peers
				if peers == "" {
					peers = "[]"
				}
				_, _ = fmt.Fprintf(w, `{"uptime":%q,"cluster":{"name":%q,"peers":%s}}`, resolverNow.Add(-a.up).Format(time.RFC3339), a.name, peers)
				return
			}
			if a.during != nil {
				a.during(c)
			}
			if a.code != 0 {
				w.WriteHeader(a.code)
			}
			_, _ = fmt.Fprint(w, a.alerts)
		}))
		_ = srv.Listener.Close()
		srv.Listener = l
		srv.Start()
		t.Cleanup(srv.Close)
		addrs = append(addrs, addr)
	}
	return &StaleResolver{Client: c, Namespace: ns, URL: "http://alertmanager.invalid:" + port,
		Lookup: func(context.Context, string) ([]string, error) { return addrs, nil },
		Now:    func() time.Time { return resolverNow }, Log: logr.Discard()}, c
}

func passes(t *testing.T, r *StaleResolver, n int) {
	t.Helper()
	for range n {
		if err := r.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func isOpen(fa *hearthrackv1beta1.HearthAlert) bool {
	return fa.Status.State == hearthrackv1beta1.AlertStateFiring && fa.Spec.EndsAt == nil
}

func alertByPrint(t *testing.T, c client.Client, fingerprint string) *hearthrackv1beta1.HearthAlert {
	t.Helper()
	var fa hearthrackv1beta1.HearthAlert
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: AlertObjectName(fingerprint)}, &fa); err != nil {
		t.Fatal(err)
	}
	return &fa
}

func TestResolverClosesOnlyWhatAlertmanagerNoLongerHolds(t *testing.T) {
	own := LocalFingerprint("storage", "m")
	recent := "00000000000000cc"
	r, c := newResolver(t, []*answers{{alerts: listing("suppressed", still), up: time.Hour}},
		openAlert(gone, 24*time.Hour), openAlert(still, 24*time.Hour), openAlert(own, 24*time.Hour), openAlert(recent, time.Minute))
	passes(t, r, 2)
	if fa := alertByPrint(t, c, gone); fa.Status.State != hearthrackv1beta1.AlertStateResolved || fa.Spec.EndsAt == nil {
		t.Errorf("stale alert not closed: state=%s endsAt=%v", fa.Status.State, fa.Spec.EndsAt)
	}
	for name, f := range map[string]string{"held by Alertmanager": still, "raised by Hearthrack": own, "just received": recent} {
		if !isOpen(alertByPrint(t, c, f)) {
			t.Errorf("%s: closed", name)
		}
	}
}

func TestResolverNeedsTwoAbsencesInARow(t *testing.T) {
	am := &answers{alerts: `[]`, up: time.Hour}
	r, c := newResolver(t, []*answers{am}, openAlert(gone, 24*time.Hour))
	check := func(when string) {
		t.Helper()
		if !isOpen(alertByPrint(t, c, gone)) {
			t.Fatalf("closed %s", when)
		}
	}
	passes(t, r, 1)
	check("on one absence")
	am.alerts = listing("active", gone)
	passes(t, r, 1)
	check("although held again")
	am.alerts = `[]`
	passes(t, r, 1)
	check("on absences with a presence between them")
	am.code = http.StatusServiceUnavailable
	if r.pass(context.Background()) == nil {
		t.Fatal("no error")
	}
	am.code = 0
	passes(t, r, 1)
	check("on absences with an unanswered pass between them")
}

func TestResolverReopensWhatAlertmanagerHoldsAgain(t *testing.T) {
	am := &answers{alerts: `[]`, up: time.Hour}
	r, c := newResolver(t, []*answers{am}, openAlert(gone, 24*time.Hour))
	passes(t, r, 2)
	if isOpen(alertByPrint(t, c, gone)) {
		t.Fatal("not closed")
	}
	am.alerts = listing("suppressed", gone)
	passes(t, r, 1)
	if isOpen(alertByPrint(t, c, gone)) {
		t.Fatal("reopened a muted alert")
	}
	am.alerts = listing("active", gone)
	passes(t, r, 1)
	if !isOpen(alertByPrint(t, c, gone)) {
		t.Fatal("not reopened")
	}
}

func TestResolverChangesNothingWithoutACompleteAnswer(t *testing.T) {
	for name, a := range map[string]*answers{
		"error":        {alerts: `[]`, code: http.StatusServiceUnavailable, up: time.Hour},
		"not JSON":     {alerts: `<html>`, up: time.Hour},
		"cut":          {alerts: `[{"fingerprint":"` + still, up: time.Hour},
		"null":         {alerts: `null`, up: time.Hour},
		"unidentified": {alerts: `[{}]`, up: time.Hour},
		"just started": {alerts: `[]`, up: time.Minute},
		"unseen peer":  {alerts: `[]`, up: time.Hour, name: "a", peers: `[{"name":"a"},{"name":"b"}]`},
	} {
		r, c := newResolver(t, []*answers{a}, openAlert(gone, 24*time.Hour))
		for range 2 {
			if r.pass(context.Background()) == nil {
				t.Errorf("%s: no error", name)
			}
		}
		if !isOpen(alertByPrint(t, c, gone)) {
			t.Errorf("%s: closed", name)
		}
	}
}

func TestResolverAsksEveryReplica(t *testing.T) {
	peers := `[{"name":"a"},{"name":"b"}]`
	first := &answers{alerts: `[]`, up: time.Hour, name: "a", peers: peers}
	second := &answers{alerts: listing("active", still), up: time.Hour, name: "b", peers: peers}
	r, c := newResolver(t, []*answers{first, second}, openAlert(gone, 24*time.Hour), openAlert(still, 24*time.Hour))
	passes(t, r, 2)
	if !isOpen(alertByPrint(t, c, still)) {
		t.Error("closed an alert the second replica holds")
	}
	if isOpen(alertByPrint(t, c, gone)) {
		t.Error("an alert no replica holds stayed open")
	}
	second.code = http.StatusServiceUnavailable
	if r.pass(context.Background()) == nil {
		t.Error("a replica that does not answer went unnoticed")
	}
}

func TestResolverLeavesAnAlertReceivedWhileItAsks(t *testing.T) {
	am := &answers{alerts: `[]`, up: time.Hour}
	r, c := newResolver(t, []*answers{am}, openAlert(gone, 24*time.Hour))
	passes(t, r, 1)
	am.during = func(c client.Client) {
		rec := &Receiver{Client: c, Namespace: ns, Now: func() time.Time { return resolverNow }, Log: logr.Discard()}
		if err := rec.Record(context.Background(), Alert{Status: StatusFiring, Fingerprint: gone,
			Labels: map[string]string{"alertname": "A"}, StartsAt: resolverNow}); err != nil {
			t.Error(err)
		}
	}
	passes(t, r, 1)
	if !isOpen(alertByPrint(t, c, gone)) {
		t.Error("closed an alert that fired again")
	}
}

func TestReceiverNamesAnAlertByItsRuleWhenItHasNoAlertname(t *testing.T) {
	r, c, _ := newReceiver(t, nil)
	if err := r.Record(context.Background(), Alert{Status: StatusFiring, Fingerprint: gone, Labels: map[string]string{"rule": "Some rule"}}); err != nil {
		t.Fatal(err)
	}
	if fa := alertByPrint(t, c, gone); fa.Spec.AlertName != "Some rule" {
		t.Errorf("got %q", fa.Spec.AlertName)
	}
}
