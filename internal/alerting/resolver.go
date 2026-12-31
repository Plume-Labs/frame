package alerting

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	framev1beta1 "github.com/hearthrack/hearthrack/api/frame/v1beta1"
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

// StaleResolver closes the FrameAlerts Alertmanager no longer holds.
//
// The webhook says each resolution once: one sent while muted, or lost with an
// Alertmanager restart, never comes again, and the FrameAlert would fire
// forever. A point-in-time event (Falco) ends here too: Alertmanager drops it
// after its resolve_timeout.
//
// Only a complete answer from an Alertmanager that has been up for resolveGrace
// closes anything; unreachable, restarting or unreadable, every alert stays as
// it is. Alerts Frame raises itself are not Alertmanager's to judge.
//
// shortcut: one Alertmanager is asked. Prometheus sends to every replica, but a
// source that posts to one of several could be missed; ask them all if that comes up.
type StaleResolver struct {
	Client    client.Client
	Namespace string
	// URL is Alertmanager's base address.
	URL  string
	HTTP *http.Client
	Now  func() time.Time
	Log  logr.Logger
}

// NeedLeaderElection is true: one replica asks and writes.
func (r *StaleResolver) NeedLeaderElection() bool { return true }

func (r *StaleResolver) Start(ctx context.Context) error {
	tick := time.NewTicker(resolveInterval)
	defer tick.Stop()
	last := ""
	for {
		msg, result := "", "ok"
		if err := r.resolveStale(ctx); err != nil {
			msg, result = err.Error(), "skipped"
		}
		staleChecks.WithLabelValues(result).Inc()
		// Logged on change only: a cluster without Alertmanager fails every pass.
		if msg != last && ctx.Err() == nil {
			if msg != "" {
				r.Log.Info("Left the open FrameAlerts unchecked", "reason", msg)
			} else {
				r.Log.Info("Checked the open FrameAlerts against Alertmanager again")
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

func (r *StaleResolver) resolveStale(ctx context.Context) error {
	// Listed before Alertmanager is asked, so an alert it raises meanwhile changes the object.
	var list framev1beta1.FrameAlertList
	if err := r.Client.List(ctx, &list, client.InNamespace(r.Namespace)); err != nil {
		return err
	}
	now := r.Now()
	held, err := r.held(ctx, now)
	if err != nil {
		return err
	}
	for i := range list.Items {
		fa := &list.Items[i]
		if fa.Status.State != framev1beta1.AlertStateFiring || len(fa.Spec.Fingerprint) != alertmanagerFingerprintLen ||
			held[fa.Spec.Fingerprint] || fa.Status.LastReceivedAt == nil || now.Sub(fa.Status.LastReceivedAt.Time) < resolveGrace {
			continue
		}
		if err := r.resolve(ctx, fa, now); apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
			continue // written to since the List: judged again on the next pass
		} else if err != nil {
			return err
		}
		staleResolved.Inc()
		r.Log.Info("Resolved FrameAlert that Alertmanager no longer holds", "name", fa.Name, "alert", fa.Spec.AlertName,
			"lastReceivedAt", fa.Status.LastReceivedAt.Time)
	}
	return nil
}

// resolve writes endsAt, then the state, each only on the version that was judged.
func (r *StaleResolver) resolve(ctx context.Context, fa *framev1beta1.FrameAlert, now time.Time) error {
	lock := client.MergeFromWithOptimisticLock{}
	orig := fa.DeepCopy()
	endsAt := metav1.NewTime(now.Truncate(time.Second))
	fa.Spec.EndsAt = &endsAt
	if err := r.Client.Patch(ctx, fa, client.MergeFromWithOptions(orig, lock)); err != nil {
		return err
	}
	orig = fa.DeepCopy()
	fa.Status.State = framev1beta1.AlertStateResolved
	return r.Client.Status().Patch(ctx, fa, client.MergeFromWithOptions(orig, lock))
}

// held is every alert Alertmanager has open, silenced and inhibited ones included.
func (r *StaleResolver) held(ctx context.Context, now time.Time) (map[string]bool, error) {
	var alerts []struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := r.get(ctx, "/api/v2/alerts?active=true&silenced=true&inhibited=true&unprocessed=true", &alerts); err != nil {
		return nil, err
	}
	if alerts == nil {
		return nil, fmt.Errorf("alertmanager answered no list")
	}
	// Asked second: a restart before the list shows here. A fresh Alertmanager
	// holds nothing until its sources send again.
	var status struct {
		Uptime time.Time `json:"uptime"`
	}
	if err := r.get(ctx, "/api/v2/status", &status); err != nil {
		return nil, err
	}
	if status.Uptime.IsZero() || now.Sub(status.Uptime) < resolveGrace {
		return nil, fmt.Errorf("alertmanager has not been up for %s", resolveGrace)
	}
	held := make(map[string]bool, len(alerts))
	for _, a := range alerts {
		if a.Fingerprint == "" {
			return nil, fmt.Errorf("alertmanager listed an alert without a fingerprint")
		}
		held[a.Fingerprint] = true
	}
	return held, nil
}

func (r *StaleResolver) get(ctx context.Context, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(r.URL, "/")+path, nil)
	if err != nil {
		return err
	}
	res, err := r.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("alertmanager answered %d", res.StatusCode)
	}
	// A body cut at the limit is not JSON any more, so it closes nothing.
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAlertmanagerBody))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, into)
}
