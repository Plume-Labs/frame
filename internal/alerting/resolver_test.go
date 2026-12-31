package alerting

import (
	"context"
	"fmt"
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

	framev1beta1 "github.com/hearthrack/hearthrack/api/frame/v1beta1"
)

var resolverNow = time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)

const (
	gone  = "00000000000000aa"
	still = "00000000000000bb"
)

func openAlert(fingerprint string, unheard time.Duration) *framev1beta1.FrameAlert {
	at := metav1.NewTime(resolverNow.Add(-unheard))
	return &framev1beta1.FrameAlert{
		ObjectMeta: metav1.ObjectMeta{Name: AlertObjectName(fingerprint), Namespace: ns},
		Spec:       framev1beta1.FrameAlertSpec{Fingerprint: fingerprint, AlertName: "A", StartsAt: at},
		Status:     framev1beta1.FrameAlertStatus{State: framev1beta1.AlertStateFiring, LastReceivedAt: &at},
	}
}

type answers struct {
	alerts string
	code   int
	up     time.Duration
	during func(client.Client) // runs while Alertmanager is being asked
}

func runResolver(t *testing.T, a answers, objs ...client.Object) (client.Client, error) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithStatusSubresource(&framev1beta1.FrameAlert{}).WithObjects(objs...).Build()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/status") {
			_, _ = fmt.Fprintf(w, `{"uptime":%q}`, resolverNow.Add(-a.up).Format(time.RFC3339))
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
	defer srv.Close()
	r := &StaleResolver{Client: c, Namespace: ns, URL: srv.URL, HTTP: srv.Client(),
		Now: func() time.Time { return resolverNow }, Log: logr.Discard()}
	return c, r.resolveStale(context.Background())
}

func alertByPrint(t *testing.T, c client.Client, fingerprint string) *framev1beta1.FrameAlert {
	t.Helper()
	var fa framev1beta1.FrameAlert
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: AlertObjectName(fingerprint)}, &fa); err != nil {
		t.Fatal(err)
	}
	return &fa
}

func TestResolverClosesOnlyWhatAlertmanagerNoLongerHolds(t *testing.T) {
	own := LocalFingerprint("storage", "m")
	recent := "00000000000000cc"
	c, err := runResolver(t, answers{alerts: `[{"fingerprint":"` + still + `"}]`, up: time.Hour},
		openAlert(gone, 24*time.Hour), openAlert(still, 24*time.Hour), openAlert(own, 24*time.Hour), openAlert(recent, time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if fa := alertByPrint(t, c, gone); fa.Status.State != framev1beta1.AlertStateResolved || fa.Spec.EndsAt == nil {
		t.Errorf("stale alert not closed: state=%s endsAt=%v", fa.Status.State, fa.Spec.EndsAt)
	}
	for name, f := range map[string]string{"held by Alertmanager": still, "raised by Frame": own, "just received": recent} {
		if fa := alertByPrint(t, c, f); fa.Status.State != framev1beta1.AlertStateFiring || fa.Spec.EndsAt != nil {
			t.Errorf("%s: closed", name)
		}
	}
}

func TestResolverClosesNothingWithoutACompleteAnswer(t *testing.T) {
	for name, a := range map[string]answers{
		"error":        {alerts: `[]`, code: http.StatusServiceUnavailable, up: time.Hour},
		"not JSON":     {alerts: `<html>`, up: time.Hour},
		"cut":          {alerts: `[{"fingerprint":"` + still, up: time.Hour},
		"null":         {alerts: `null`, up: time.Hour},
		"unidentified": {alerts: `[{}]`, up: time.Hour},
		"just started": {alerts: `[]`, up: time.Minute},
	} {
		c, err := runResolver(t, a, openAlert(gone, 24*time.Hour))
		if err == nil {
			t.Errorf("%s: no error", name)
		}
		if fa := alertByPrint(t, c, gone); fa.Status.State != framev1beta1.AlertStateFiring || fa.Spec.EndsAt != nil {
			t.Errorf("%s: closed", name)
		}
	}
}

func TestResolverLeavesAnAlertReceivedWhileItAsks(t *testing.T) {
	c, err := runResolver(t, answers{alerts: `[]`, up: time.Hour, during: func(c client.Client) {
		rec := &Receiver{Client: c, Namespace: ns, Now: func() time.Time { return resolverNow }, Log: logr.Discard()}
		if err := rec.Record(context.Background(), Alert{Status: StatusFiring, Fingerprint: gone,
			Labels: map[string]string{"alertname": "A"}, StartsAt: resolverNow}); err != nil {
			t.Error(err)
		}
	}}, openAlert(gone, 24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if fa := alertByPrint(t, c, gone); fa.Status.State != framev1beta1.AlertStateFiring || fa.Spec.EndsAt != nil {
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
