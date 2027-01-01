package services

import (
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	hearthServiceReady = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "hearthrack_service_ready_total",
		Help: "Total number of HearthService reconciles that reached Ready.",
	})
	hearthServiceProvisionFailed = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "hearthrack_service_provision_failed_total",
		Help: "Total number of HearthService provisioning attempts that returned an error.",
	})
	hearthServiceUnknownType = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "hearthrack_service_unknown_type_total",
		Help: "Total number of HearthService reconciles for a type no provider answers to.",
	})
)

func init() {
	metrics.Registry.MustRegister(
		hearthServiceReady, hearthServiceProvisionFailed, hearthServiceUnknownType)
}
