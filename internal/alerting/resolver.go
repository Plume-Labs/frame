package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

const (
	resolveInterval = 5 * time.Minute
	// How long an alert must have gone unheard, and Alertmanager been up,
	// before its absence means anything. Not under lastReceivedRefresh: past it
	// every resend writes, so an alert heard since the List fails the
	// resourceVersion check below instead of being closed.
	resolveGrace = lastReceivedRefresh
	// Alertmanager's own fingerprints are 16 digits; LocalFingerprint's are 32.
	alertmanagerFingerprintLen = 16
	maxAlertmanagerBody        = 32 << 20
)

// StaleResolver brings the registry back in line with what Alertmanager holds.
//
// The webhook says each resolution once: one sent while muted, or lost with an
// Alertmanager restart, never comes again, and the HearthAlert would fire
// forever. A point-in-time event (Falco) ends here too: Alertmanager drops it
// after its resolve_timeout.
//
// An alert is closed after two passes in a row without it, and opened again if
// Alertmanager holds it after all: Alertmanager itself stays silent about an
// alert that comes back within repeat_interval.
//
// Only a complete answer, from every replica, each up for resolveGrace, changes
// anything. Alerts Hearthrack raises itself are not Alertmanager's to judge.
type StaleResolver struct {
	Client    client.Client
	Namespace string
	// URL is Alertmanager's base address. Every address its host resolves to is asked.
	URL string
	// Lookup is net.DefaultResolver.LookupHost when nil.
	Lookup func(ctx context.Context, host string) ([]string, error)
	Now    func() time.Time
	Log    logr.Logger

	// absent are the open alerts the last pass did not find. A pass that could not judge empties it.
	absent map[string]bool
}

// NeedLeaderElection is true: one replica asks and writes.
func (r *StaleResolver) NeedLeaderElection() bool { return true }

func (r *StaleResolver) Start(ctx context.Context) error {
	tick := time.NewTicker(resolveInterval)
	defer tick.Stop()
	last := ""
	for {
		msg, result := "", "ok"
		if err := r.pass(ctx); err != nil {
			msg, result = err.Error(), "skipped"
		}
		staleChecks.WithLabelValues(result).Inc()
		// Logged on change only: a cluster without Alertmanager fails every pass.
		if msg != last && ctx.Err() == nil {
			if msg != "" {
				r.Log.Info("Left the HearthAlerts unchecked", "reason", msg)
			} else {
				r.Log.Info("Checked the HearthAlerts against Alertmanager again")
			}
			last = msg
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (r *StaleResolver) pass(ctx context.Context) error {
	before := r.absent
	r.absent = nil
	// Listed before Alertmanager is asked, so an alert it raises meanwhile changes the object.
	var list hearthrackv1beta1.HearthAlertList
	if err := r.Client.List(ctx, &list, client.InNamespace(r.Namespace)); err != nil {
		return err
	}
	now := r.Now()
	held, err := r.held(ctx, now)
	if err != nil {
		return err
	}
	absent := map[string]bool{}
	for i := range list.Items {
		fa := &list.Items[i]
		if len(fa.Spec.Fingerprint) != alertmanagerFingerprintLen {
			continue
		}
		alert, there := held[fa.Spec.Fingerprint]
		var err error
		switch fa.Status.State {
		case hearthrackv1beta1.AlertStateResolved:
			// A silenced or inhibited alert is one the webhook would not have sent either.
			if !there || alert.Status.State != "active" {
				continue
			}
			err = r.reopen(ctx, fa, alert, now)
		case hearthrackv1beta1.AlertStateFiring:
			if there || fa.Status.LastReceivedAt == nil || now.Sub(fa.Status.LastReceivedAt.Time) < resolveGrace {
				continue
			}
			if !before[fa.Name] {
				absent[fa.Name] = true
				continue
			}
			err = r.resolve(ctx, fa, now)
		default:
			continue
		}
		// A conflict: written to since the List, so judged afresh by the next passes.
		if err != nil && !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
			return err
		}
	}
	r.absent = absent
	return nil
}

func (r *StaleResolver) resolve(ctx context.Context, fa *hearthrackv1beta1.HearthAlert, now time.Time) error {
	heard := fa.Status.LastReceivedAt.Time
	endsAt := metav1.NewTime(now.Truncate(time.Second))
	if err := r.write(ctx, fa, func() { fa.Spec.EndsAt = &endsAt },
		func() { fa.Status.State = hearthrackv1beta1.AlertStateResolved }); err != nil {
		return err
	}
	staleResolved.Inc()
	r.Log.Info("Resolved HearthAlert that Alertmanager no longer holds",
		"name", fa.Name, "alert", fa.Spec.AlertName, "lastReceivedAt", heard)
	return nil
}

func (r *StaleResolver) reopen(ctx context.Context, fa *hearthrackv1beta1.HearthAlert, alert heldAlert, now time.Time) error {
	if err := r.write(ctx, fa, func() {
		fa.Spec.EndsAt = nil
		if !alert.StartsAt.IsZero() {
			fa.Spec.StartsAt = metav1.NewTime(alert.StartsAt.Truncate(time.Second))
		}
	}, func() {
		fa.Status.State = hearthrackv1beta1.AlertStateFiring
		heard := metav1.NewTime(now)
		fa.Status.LastReceivedAt = &heard
	}); err != nil {
		return err
	}
	reopened.Inc()
	r.Log.Info("Reopened HearthAlert that Alertmanager still holds", "name", fa.Name, "alert", fa.Spec.AlertName)
	return nil
}

// write patches the spec, then the status, each only on the version that was judged.
func (r *StaleResolver) write(ctx context.Context, fa *hearthrackv1beta1.HearthAlert, spec, status func()) error {
	lock := client.MergeFromWithOptimisticLock{}
	orig := fa.DeepCopy()
	spec()
	if err := r.Client.Patch(ctx, fa, client.MergeFromWithOptions(orig, lock)); err != nil {
		return err
	}
	orig = fa.DeepCopy()
	status()
	return r.Client.Status().Patch(ctx, fa, client.MergeFromWithOptions(orig, lock))
}

type heldAlert struct {
	Fingerprint string    `json:"fingerprint"`
	StartsAt    time.Time `json:"startsAt"`
	Status      struct {
		State string `json:"state"`
	} `json:"status"`
}

type peer struct {
	Name string `json:"name"`
}

// held is every alert any replica has open, silenced and inhibited ones included.
// It fails unless every replica answered.
func (r *StaleResolver) held(ctx context.Context, now time.Time) (map[string]heldAlert, error) {
	base, err := url.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	lookup := r.Lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	addrs, err := lookup(ctx, base.Hostname())
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%s has no address", base.Hostname())
	}
	held := map[string]heldAlert{}
	asked, peers := map[string]bool{}, map[string]bool{}
	for _, addr := range addrs {
		name, others, err := r.ask(ctx, addr, now, held)
		if err != nil {
			return nil, fmt.Errorf("alertmanager at %s: %w", addr, err)
		}
		asked[name] = true
		for _, p := range others {
			peers[p.Name] = true
		}
	}
	// Behind a Service with one address, the other replicas only show as peers.
	for p := range peers {
		if !asked[p] {
			return nil, fmt.Errorf("alertmanager has %d replicas, %d answered: give the address of a headless Service", len(peers), len(asked))
		}
	}
	return held, nil
}

// ask adds the alerts of the replica at addr to held, and returns its name and its peers.
func (r *StaleResolver) ask(ctx context.Context, addr string, now time.Time, held map[string]heldAlert) (string, []peer, error) {
	transport := &http.Transport{DialContext: func(ctx context.Context, network, target string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(target)
		if err != nil {
			return nil, err
		}
		return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(addr, port))
	}}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Timeout: 10 * time.Second, Transport: transport}

	var alerts []heldAlert
	if err := r.get(ctx, httpClient, "/api/v2/alerts?active=true&silenced=true&inhibited=true&unprocessed=true", &alerts); err != nil {
		return "", nil, err
	}
	if alerts == nil {
		return "", nil, errors.New("answered no list")
	}
	// Asked second: a restart before the list shows here. A fresh Alertmanager
	// holds nothing until its sources send again.
	var status struct {
		Uptime  time.Time `json:"uptime"`
		Cluster struct {
			Name  string `json:"name"`
			Peers []peer `json:"peers"`
		} `json:"cluster"`
	}
	if err := r.get(ctx, httpClient, "/api/v2/status", &status); err != nil {
		return "", nil, err
	}
	if status.Uptime.IsZero() || now.Sub(status.Uptime) < resolveGrace {
		return "", nil, fmt.Errorf("not up for %s yet", resolveGrace)
	}
	for _, a := range alerts {
		if a.Fingerprint == "" {
			return "", nil, errors.New("listed an alert without a fingerprint")
		}
		// Active on one replica is active: only the others may know it muted.
		if held[a.Fingerprint].Status.State != "active" {
			held[a.Fingerprint] = a
		}
	}
	return status.Cluster.Name, status.Cluster.Peers, nil
}

func (r *StaleResolver) get(ctx context.Context, httpClient *http.Client, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(r.URL, "/")+path, nil)
	if err != nil {
		return err
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("answered %d", res.StatusCode)
	}
	// A body cut at the limit is not JSON any more, so it closes nothing.
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAlertmanagerBody))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, into)
}
