package alerting

import (
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	receiverRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "hearthrack_alert_receiver_requests_total",
		Help: "Alertmanager webhook requests, by HTTP answer.",
	}, []string{"code"})
	alertsReceived = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "hearthrack_alerts_received_total",
		Help: "Alerts received from Alertmanager, by state.",
	}, []string{"state"})
	deliveries = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "hearthrack_alert_deliveries_total",
		Help: "Relay attempts to subscriptions, by result (delivered, retry, permanent).",
	}, []string{"subscription", "result"})
	pendingDeliveries = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "hearthrack_alert_pending_deliveries",
		Help: "Alerts whose current state is not yet delivered to the subscription.",
	}, []string{"subscription"})
	staleChecks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "hearthrack_alert_stale_checks_total",
		Help: "Comparisons of the open HearthAlerts with Alertmanager, by result (ok, skipped).",
	}, []string{"result"})
	staleResolved = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "hearthrack_alerts_stale_resolved_total",
		Help: "HearthAlerts closed because Alertmanager no longer held them: resolutions the webhook never brought.",
	})
	reopened = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "hearthrack_alerts_reopened_total",
		Help: "Resolved HearthAlerts opened again because Alertmanager still held them.",
	})
)

func init() {
	metrics.Registry.MustRegister(receiverRequests, alertsReceived, deliveries, pendingDeliveries, staleChecks, staleResolved, reopened)
}
