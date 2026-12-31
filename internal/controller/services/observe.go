package services

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// readGap is the least time between two reads of one instance. A variable only so a test
// can read twice in a row.
var readGap = metricsRequeue

const (
	// metricsRequeue is how often a Ready instance's load is read.
	metricsRequeue = 30 * time.Second
	// metricsRefresh is how old status.metrics may get before it is written again with
	// nothing changed: a reader counts it stale after two minutes.
	metricsRefresh = time.Minute
	// conditionMetrics says whether the load could be read. It never touches Ready.
	conditionMetrics = "MetricsAvailable"

	reasonMetricsRead   = "MetricsRead"
	reasonMetricsUnread = "MetricsUnread"
	maxMetricsMessage   = 256
)

// observe reads the load of a Ready instance whose provider can say it, and publishes it
// in status.metrics. It never fails the reconcile: a read that failed leaves the last
// figures to go stale and says why in the MetricsAvailable condition. It returns when to
// read again, zero for an instance with nothing to read.
func (r *HearthServiceReconciler) observe(ctx context.Context, svc *servicesv1beta1.HearthService, prov provider.Provisioner) time.Duration {
	observer, ok := prov.(provider.Observer)
	if !ok {
		return 0
	}
	// Our own status write wakes this reconcile again at once: figures read less than one
	// period ago are not read again, or a moving gauge would write in a loop.
	if m := svc.Status.Metrics; m != nil {
		if age := time.Since(m.ObservedAt.Time); age >= 0 && age < readGap {
			return readGap - age
		}
	}
	got, err := observer.Observe(ctx, svc)
	cond := metav1.Condition{Type: conditionMetrics, Status: metav1.ConditionTrue, Reason: reasonMetricsRead,
		Message: "status.metrics was read from the engine", ObservedGeneration: svc.Generation}
	switch {
	case err != nil:
		msg := err.Error()
		if len(msg) > maxMetricsMessage {
			msg = msg[:maxMetricsMessage]
		}
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, reasonMetricsUnread, msg
		got = svc.Status.Metrics // left to go stale
	case got == nil && svc.Status.Metrics == nil && meta.FindStatusCondition(svc.Status.Conditions, conditionMetrics) == nil:
		return 0
	}

	old := svc.Status.Metrics
	existing := meta.FindStatusCondition(svc.Status.Conditions, conditionMetrics)
	same := existing != nil && existing.Status == cond.Status && existing.Reason == cond.Reason &&
		existing.Message == cond.Message && existing.ObservedGeneration == cond.ObservedGeneration
	if err == nil && got != nil && old != nil && !notable(old, got) && time.Since(old.ObservedAt.Time) < metricsRefresh {
		got = old // nothing worth a write: the figures keep their time
	}
	if same && got == old {
		return requeueFor(err, got)
	}

	var fresh servicesv1beta1.HearthService
	if gerr := r.Get(ctx, client.ObjectKeyFromObject(svc), &fresh); gerr != nil {
		return requeueFor(err, got)
	}
	fresh.Status.Metrics = got
	if err == nil && got == nil {
		meta.RemoveStatusCondition(&fresh.Status.Conditions, conditionMetrics)
	} else {
		meta.SetStatusCondition(&fresh.Status.Conditions, cond)
	}
	if uerr := r.Status().Update(ctx, &fresh); uerr != nil {
		logf.FromContext(ctx).Error(uerr, "Could not write HearthService metrics", "name", svc.Name)
		return metricsRequeue
	}
	svc.Status.Metrics, svc.Status.Conditions = fresh.Status.Metrics, fresh.Status.Conditions
	return requeueFor(err, got)
}

// requeueFor keeps reading while there is, or was, something to read.
func requeueFor(err error, got *servicesv1beta1.ServiceMetrics) time.Duration {
	if err != nil || got != nil {
		return metricsRequeue
	}
	return 0
}

// notable says whether b differs from a by more than a reader would see on a gauge.
func notable(a, b *servicesv1beta1.ServiceMetrics) bool {
	if a.GPUName != b.GPUName {
		return true
	}
	apart := func(x, y *int32, step int32) bool {
		if (x == nil) != (y == nil) {
			return true
		}
		return x != nil && (*x/step != *y/step)
	}
	apart64 := func(x, y *int64, step int64) bool {
		if (x == nil) != (y == nil) {
			return true
		}
		return x != nil && (*x/step != *y/step)
	}
	return apart(a.GPUUtilPercent, b.GPUUtilPercent, 5) ||
		apart64(a.GPUMemoryUsedMiB, b.GPUMemoryUsedMiB, 64) ||
		apart64(a.GPUMemoryTotalMiB, b.GPUMemoryTotalMiB, 1) ||
		apart(a.Queued, b.Queued, 1) || apart(a.Running, b.Running, 1) || apart(a.Parallel, b.Parallel, 1) ||
		apart(a.TokensPerSecond, b.TokensPerSecond, 5)
}
