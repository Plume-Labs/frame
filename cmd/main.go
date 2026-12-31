/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	framev1alpha1 "github.com/hearthrack/hearthrack/api/frame/v1alpha1"
	framev1beta1 "github.com/hearthrack/hearthrack/api/frame/v1beta1"
	servicesv1alpha1 "github.com/hearthrack/hearthrack/api/services/v1alpha1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/alerting"
	"github.com/hearthrack/hearthrack/internal/cephmgr"
	controller "github.com/hearthrack/hearthrack/internal/controller/frame"
	servicescontroller "github.com/hearthrack/hearthrack/internal/controller/services"
	"github.com/hearthrack/hearthrack/internal/provision"
	"github.com/hearthrack/hearthrack/internal/services/provider"
	"github.com/hearthrack/hearthrack/internal/services/provider/cache"
	"github.com/hearthrack/hearthrack/internal/services/provider/inference"
	"github.com/hearthrack/hearthrack/internal/services/provider/objects"
	"github.com/hearthrack/hearthrack/internal/services/provider/postgres"
	webhookcorev1 "github.com/hearthrack/hearthrack/internal/webhook/core/v1"
	webhookv1beta1 "github.com/hearthrack/hearthrack/internal/webhook/frame/v1beta1"
	webhookservicesv1beta1 "github.com/hearthrack/hearthrack/internal/webhook/services/v1beta1"
	// +kubebuilder:scaffold:imports
)

const enableWebhooksEnv = "ENABLE_WEBHOOKS"

// webhooksDisabled is the ENABLE_WEBHOOKS value that turns admission webhooks off.
const webhooksDisabled = "false"

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

// validateProvisiondMediaURL refuses a -provisiond-media-url that is set but
// unusable. It delegates the shape check to provision.ValidateMediaURL, the
// same one frame-provisiond runs on MEDIA_URL and the FrameInstall
// controller runs before it touches a machine -- one check, three callers,
// rather than three copies to drift.
//
// **An unset value is not an error here.** It used to be, and it made a flag
// only the FrameInstall controller uses a hard start-up gate for the whole
// operator: a cluster that runs Frame and will never provision a machine
// could not upgrade. Unset is now refused at FrameInstall reconciliation
// instead (frameinstall_controller.go), where it is actually needed and
// where the refusal reaches the operator who asked for the install rather
// than a CrashLoopBackOff nobody connected to it.
func validateProvisiondMediaURL(raw string) error {
	if raw == "" {
		return nil
	}
	// Syntax only, not provision.ValidateMediaURL: both shipped manifests
	// default this flag to http://ci-placeholder.invalid:30581, and the
	// full check refuses .invalid. Applying it here would CrashLoop the
	// manager on the documented `kubectl apply -k config/default` path --
	// which is the boot gate I7 removed, reintroduced by a different
	// route. The placeholder is refused where it matters instead, at
	// FrameInstall reconciliation, which names it on the object.
	if err := provision.ValidateMediaURLSyntax(raw); err != nil {
		return fmt.Errorf("-provisiond-media-url %w", err)
	}
	return nil
}

// cephClusterNamespace and cephClusterName name the CephCluster this manager
// reads for FrameStorage health and capacity. deploy/ceph/cluster.yaml, the
// CephCluster this repository ships, puts both the object and its rook
// operator in "rook-ceph" -- there is no flag for this yet because Frame
// expects exactly one CephCluster, named and placed as that manifest does. The same
// assumption backs readCephCapacity's CephBlockPool lookup below: a pool
// backing a FrameStorage entry's StorageClass lives in this namespace too.
const (
	cephClusterNamespace = "rook-ceph"
	cephClusterName      = "rook-ceph"
)

var cephClusterGVK = schema.GroupVersionKind{Group: "ceph.rook.io", Version: "v1", Kind: "CephCluster"}

// readCephHealth returns a controller.FrameStorageReconciler.CephHealth that
// reads status.ceph.health and status.ceph.details off the live CephCluster,
// unstructured: the manager's scheme has no Go type for a rook CRD, and it
// must not gain one just to read two fields.
//
// A missing CephCluster -- no rook installed, or the CRD itself absent --
// comes back as an error here, same as any other read failure. It is
// reconcileHealth's job, not this function's, to turn that into Unknown
// rather than Ready: this function only reports what it saw.
func readCephHealth(c client.Client) func(context.Context) (string, []string, error) {
	return func(ctx context.Context) (string, []string, error) {
		cc := &unstructured.Unstructured{}
		cc.SetGroupVersionKind(cephClusterGVK)
		if err := c.Get(ctx, client.ObjectKey{Namespace: cephClusterNamespace, Name: cephClusterName}, cc); err != nil {
			return "", nil, fmt.Errorf("reading CephCluster %s/%s: %w", cephClusterNamespace, cephClusterName, err)
		}

		health, _, err := unstructured.NestedString(cc.Object, "status", "ceph", "health")
		if err != nil {
			return "", nil, fmt.Errorf("reading status.ceph.health off CephCluster %s/%s: %w",
				cephClusterNamespace, cephClusterName, err)
		}

		details, _, err := unstructured.NestedMap(cc.Object, "status", "ceph", "details")
		if err != nil {
			return "", nil, fmt.Errorf("reading status.ceph.details off CephCluster %s/%s: %w",
				cephClusterNamespace, cephClusterName, err)
		}
		reasons := make([]string, 0, len(details))
		for _, v := range details {
			entry, ok := v.(map[string]any)
			if !ok {
				continue
			}
			if msg, ok := entry["message"].(string); ok && msg != "" {
				reasons = append(reasons, msg)
			}
		}
		// details is a map: iteration order is not stable, and neither is the
		// order screens or tests would see reason-by-reason otherwise.
		sort.Strings(reasons)

		return health, reasons, nil
	}
}

// readCephCapacity returns a controller.FrameStorageReconciler.CephCapacity
// that reads status.ceph.capacity (bytesTotal, bytesUsed) off the same
// CephCluster readCephHealth reads, and the replication factor off the
// CephBlockPool backing the given StorageClass.
//
// A failure to reach the CephCluster itself, or to read its capacity
// fields, is a function error -- raw and used are not known at all, and
// reconcileCapacity's contract for an error is to leave status.capacity
// untouched. A failure to resolve the replication factor specifically
// (the class does not exist, names no pool, or the pool has no
// spec.replicated.size) is not treated the same way: raw and used are
// already known independent of any one class, so it comes back as
// replication 0 (unknown) with a nil error -- reconcileCapacity's rule is
// what refuses to turn that into a usable figure, not this function.
//
// Known limits of the usable figure this feeds, stated rather than hidden
// (docs/storage-mgr-account.md, "Usable capacity"):
//
//   - the raw figure is the whole cluster's, every device class together;
//     a pool whose CRUSH rule selects one class (or, as on the park, a mix
//     of classes per replica) can only use part of it, so usable is
//     overstated when classes differ in size;
//   - an erasure-coded pool has no spec.replicated.size: replication reads
//     0 and usable stays unknown rather than guessed.
//
// Ceph's own per-pool answer is max_avail (ceph_pool_max_avail), which the
// console already shows per pool from Prometheus; the manager has no
// Prometheus client, so it is not used here.
func readCephCapacity(c client.Client) func(context.Context, string) (uint64, uint64, int32, error) {
	return func(ctx context.Context, storageClassName string) (uint64, uint64, int32, error) {
		cc := &unstructured.Unstructured{}
		cc.SetGroupVersionKind(cephClusterGVK)
		if err := c.Get(ctx, client.ObjectKey{Namespace: cephClusterNamespace, Name: cephClusterName}, cc); err != nil {
			return 0, 0, 0, fmt.Errorf("reading CephCluster %s/%s: %w", cephClusterNamespace, cephClusterName, err)
		}

		rawBytes, _, err := unstructured.NestedInt64(cc.Object, "status", "ceph", "capacity", "bytesTotal")
		if err != nil {
			return 0, 0, 0, fmt.Errorf("reading status.ceph.capacity.bytesTotal off CephCluster %s/%s: %w",
				cephClusterNamespace, cephClusterName, err)
		}
		usedBytes, _, err := unstructured.NestedInt64(cc.Object, "status", "ceph", "capacity", "bytesUsed")
		if err != nil {
			return 0, 0, 0, fmt.Errorf("reading status.ceph.capacity.bytesUsed off CephCluster %s/%s: %w",
				cephClusterNamespace, cephClusterName, err)
		}

		return uint64(rawBytes), uint64(usedBytes), readReplicationFactor(ctx, c, storageClassName), nil
	}
}

// readReplicationFactor returns 0 (unknown) rather than an error whenever
// it cannot resolve one: the StorageClass may not exist yet, may name no
// pool, or the CephBlockPool it names may ship with no explicit
// spec.replicated.size. Any of those is exactly the "unknown replication"
// case reconcileCapacity's rule 2 exists for, not a reason to fail the
// whole capacity read.
func readReplicationFactor(ctx context.Context, c client.Client, storageClassName string) int32 {
	var sc storagev1.StorageClass
	if err := c.Get(ctx, client.ObjectKey{Name: storageClassName}, &sc); err != nil {
		return 0
	}
	poolName := sc.Parameters["pool"]
	if poolName == "" {
		return 0
	}

	pool := &unstructured.Unstructured{}
	pool.SetGroupVersionKind(schema.GroupVersionKind{Group: "ceph.rook.io", Version: "v1", Kind: "CephBlockPool"})
	if err := c.Get(ctx, client.ObjectKey{Namespace: cephClusterNamespace, Name: poolName}, pool); err != nil {
		return 0
	}
	size, found, err := unstructured.NestedInt64(pool.Object, "spec", "replicated", "size")
	if err != nil || !found {
		return 0
	}
	return int32(size)
}

// cephPlacementReader wires the ceph-mgr reader: the account from the
// frame-ceph-dashboard Secret, and every login written ahead to
// frame-ceph-dashboard-state, both in the manager's namespace. Without a
// namespace there is no account to read and nothing to keep.
func cephPlacementReader(mgr ctrl.Manager, namespace string) *cephmgr.Reader {
	r := &cephmgr.Reader{Load: cephmgr.SecretLoader(mgr.GetAPIReader(), namespace)}
	if namespace != "" {
		r.Gate = &cephmgr.SecretLoginGate{Reader: mgr.GetAPIReader(), Writer: mgr.GetClient(), Namespace: namespace}
	}
	return r
}

// unconfiguredWiper is the FrameDiskClaim controller's destructive backend on
// this build. The implementation that actually runs sgdisk/ceph-volume
// against a node is deliberately not part of this lot — it is a physical,
// human-supervised act against a chosen machine, not something a manager
// rollout should be able to trigger on its own. Wiring this stand-in instead
// of leaving Wiper nil means a FrameDiskClaim created against this
// deployment never reaches a nil-pointer panic and never silently does
// nothing: every method errors, and the controller requeues on that error
// (R14 — a destructive object must not turn a read failure into a
// permanent, terminal Failed) — so what an operator sees is this error
// repeating in the manager's log on every retry, not a phase on the object.
type unconfiguredWiper struct{}

func (unconfiguredWiper) ReadMarker(_ context.Context, _, _ string) (string, bool, error) {
	return "", false, errors.New("destructive backend not configured: this build ships FrameDiskClaim's guards only")
}

func (unconfiguredWiper) Claim(_ context.Context, _, _, _, _ string) error {
	return errors.New("destructive backend not configured: this build ships FrameDiskClaim's guards only")
}

func (unconfiguredWiper) MarkComplete(_ context.Context, _, _, _ string) error {
	return errors.New("destructive backend not configured: this build ships FrameDiskClaim's guards only")
}

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	// Both versions of both groups, and the spokes are not optional.
	// controller-runtime registers the /convert handler from
	// registerConversionWebhook, which first asks conversion.IsConvertible
	// whether the type has more than one GVK **in this scheme**. Nothing in
	// the operator uses the v1alpha1 Go types any more — every controller and
	// webhook is on the hub — so a sweep that retypes the operator onto
	// v1beta1 will happily drop these two lines, leaving one GVK per
	// GroupKind, IsConvertible false, and no /convert served at all. The CRDs
	// still declare strategy: Webhook, so every read and write at v1alpha1
	// then fails with a 404 from the webhook server. cmd/scheme_test.go pins
	// this; do not delete either without deleting that too.
	utilruntime.Must(framev1alpha1.AddToScheme(scheme))
	utilruntime.Must(servicesv1alpha1.AddToScheme(scheme))
	utilruntime.Must(framev1beta1.AddToScheme(scheme))
	utilruntime.Must(servicesv1beta1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// managerCache is what the manager keeps in memory, and what it reads live.
// The test builds a real cache from these same options, so the two cannot drift.
//
// No label selector narrows any type: each one the manager caches holds objects
// it must see without having marked them. An adopted Deployment and its Service
// carry nothing of ours, a StatefulSet another tool made must be seen to be
// refused, and the Jobs come from two producers under two different labels.
func managerCache() (crcache.Options, client.Options) {
	return crcache.Options{
			// Nothing in the manager reads managedFields, often the largest
			// part of an object. An Update sent without them keeps the server's.
			DefaultTransform: crcache.TransformStripManagedFields(),
			ByObject: map[client.Object]crcache.ByObject{
				// A per-type transform replaces the default one, so this strips
				// managedFields too. The image list grows with what a node has
				// pulled and nothing here reads it; Nodes are only merge-patched,
				// and a merge patch from a copy without it leaves it alone.
				&corev1.Node{}: {Transform: stripNode},
			},
		}, client.Options{
			Cache: &client.CacheOptions{
				// Secrets are read through the live apiserver, never the cache.
				// By default controller-runtime serves a client Get from an
				// informer, and starting an informer over a type is a
				// cluster-wide List+Watch of it — so a single by-name Get of one
				// Secret would silently require, and then continuously exercise,
				// the right to read every Secret in the cluster, holding them all
				// in memory besides.
				//
				// Every Secret this manager touches is named: a FrameMachine's
				// BMC credentials, the API-key Secret the inference provider
				// owns, and the binding coordinates in
				// internal/controller/services/binding.go. None of them is
				// enumerated, so none of them needs a cache. Disabling it here is
				// what lets the rbac markers on those controllers drop list and
				// watch on secrets; putting Secrets back in the cache would break
				// the manager at startup with a Forbidden on the initial List,
				// not silently degrade.
				//
				// This is the same reasoning already applied one level down to
				// PersistentVolumeClaims, which the inference provider reaches
				// through mgr.GetAPIReader() for exactly this reason.
				//
				// Pods are read live too: one cached read anywhere would hold
				// every pod of the cluster in memory, and the manager watches
				// none. Every read is by namespace, label or node, except the
				// GPU and placement checks of the inference provider, which
				// must see every pod: they run at admission only, and now pay
				// one LIST there.
				DisableFor: []client.Object{&corev1.Secret{}, &corev1.Pod{}},
			},
		}
}

func stripNode(in any) (any, error) {
	if n, ok := in.(*corev1.Node); ok {
		n.ManagedFields = nil
		n.Status.Images = nil
	}
	return in, nil
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var inferenceGPUMemoryMiB int64
	var provisiondBuildURL string
	var provisiondMediaURL string
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	flag.Int64Var(&inferenceGPUMemoryMiB, "inference-gpu-memory-mib", 7680,
		"Usable GPU memory per card, in MiB, that inference instances are sized against. "+
			"Defaults to 7680 (an 8 GB-class card); set it to your GPUs' usable memory.")
	flag.StringVar(&provisiondBuildURL, "provisiond-build-url", "http://frame-provisiond:8080",
		"The in-cluster build API of frame-provisiond (config/provisiond/service.yaml's ClusterIP Service), "+
			"which this manager posts a Spec to.")
	flag.StringVar(&provisiondMediaURL, "provisiond-media-url", "",
		"The base URL a machine's BMC -- on the management network, not the pod network -- can reach "+
			"frame-provisiond's media listener at (config/provisiond/service.yaml's frame-provisiond-media Service, "+
			"ClusterIP and so unreachable from the BMCs until the operator exposes it). "+
			"FrameInstall fails until this is set: there is no address a BMC could safely default to.")
	var machineProbeInterval time.Duration
	flag.DurationVar(&machineProbeInterval, "machine-probe-interval", controller.DefaultProbeInterval,
		"Delay between two successful Redfish probes of a FrameMachine's BMC, stretched by up to 10% at random "+
			"so machines do not probe in step. Values under "+
			controller.MinProbeInterval.String()+" are raised to it: every probe is a full walk of a slow BMC. "+
			"A failed probe backs off from 5m, doubling up to 30m.")
	var machineProbeWorkers int
	flag.IntVar(&machineProbeWorkers, "machine-probe-workers", controller.DefaultProbeWorkers,
		"How many FrameMachines are probed at once. One BMC is never probed by two workers at once; "+
			"an iLO 4 probe takes about 13s, so each worker keeps up with roughly interval/13s machines.")
	var alertReceiverAddr, alertNamespace, alertTokenSecret, alertmanagerURL string
	var alertRetentionDays int
	flag.StringVar(&alertReceiverAddr, "alert-receiver-bind-address", ":8445",
		"Address of the Alertmanager webhook receiver. Set to 0 to disable it.")
	flag.StringVar(&alertNamespace, "alert-namespace", "frame-system",
		"Namespace holding FrameAlerts, FrameAlertSubscriptions and their token Secrets.")
	flag.StringVar(&alertTokenSecret, "alert-receiver-token-secret", "frame-alert-receiver-token",
		"Secret (key `token`) Alertmanager must present as a bearer token.")
	flag.StringVar(&alertmanagerURL, "alertmanager-url", "http://alertmanager-operated.monitoring.svc:9093",
		"Alertmanager asked which alerts it still holds, to close the FrameAlerts whose resolution never came. "+
			"With several replicas, a headless Service: every address is asked. "+
			"The default is the one the Prometheus Operator creates. Empty disables the check.")
	flag.IntVar(&alertRetentionDays, "alert-retention-days", 14,
		"Days a resolved, fully delivered FrameAlert is kept before purge.")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// Checked here, in the first second, rather than left to surface only
	// once a FrameInstall is created and a built image asks the BMC to
	// fetch its autoinstall seed from a URL that turns out to be malformed -- the same
	// reasoning cmd/provisiond's validateMediaURL is built on, and the same
	// check, because a relative "/iso/<token>.iso" handed to an HTTPImageStore
	// with no MediaURL configured would otherwise be built into an image's
	// boot arguments and fail only on real hardware, twenty minutes in.
	if err := validateProvisiondMediaURL(provisiondMediaURL); err != nil {
		setupLog.Error(err, "invalid -provisiond-media-url")
		os.Exit(1)
	}
	if provisiondMediaURL == "" {
		setupLog.Info("no -provisiond-media-url is set: FrameInstall reconciliation will refuse " +
			"rather than build images whose boot arguments point nowhere; every other controller is unaffected")
	} else if err := provision.ValidateMediaURL(provisiondMediaURL); err != nil {
		// The shipped placeholder: well formed, so the manager starts, but
		// no BMC can resolve it. Said once here so the operator reading the
		// start-up log learns it before the first FrameInstall fails on it.
		setupLog.Info("-provisiond-media-url cannot be reached by any BMC: FrameInstall reconciliation will refuse "+
			"until frame-provisiond-media is exposed and this flag names it; every other controller is unaffected",
			"reason", err.Error())
	}

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("Disabling HTTP/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	// Initial webhook TLS options
	webhookTLSOpts := tlsOpts
	webhookServerOptions := webhook.Options{
		TLSOpts: webhookTLSOpts,
	}

	if len(webhookCertPath) > 0 {
		setupLog.Info("Initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", webhookCertPath, "webhook-cert-name", webhookCertName, "webhook-cert-key", webhookCertKey)

		webhookServerOptions.CertDir = webhookCertPath
		webhookServerOptions.CertName = webhookCertName
		webhookServerOptions.KeyName = webhookCertKey
	}

	webhookServer := webhook.NewServer(webhookServerOptions)

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If the certificate is not specified, controller-runtime will automatically
	// generate self-signed certificates for the metrics server. While convenient for development and testing,
	// this setup is not recommended for production.
	//
	// TODO(user): If you enable certManager, uncomment the following lines:
	// - [METRICS-WITH-CERTS] at config/default/kustomization.yaml to generate and use certificates
	// managed by cert-manager for the metrics server.
	// - [PROMETHEUS-WITH-CERTS] at config/prometheus/kustomization.yaml for TLS certification.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	cacheOptions, clientOptions := managerCache()
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsServerOptions,
		// What is cached and what is read live: see managerCache below.
		Cache:                  cacheOptions,
		Client:                 clientOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "b9bf5a0e.plume-labs.io",
		// The kubebuilder defaults (15s/10s/2s) assume the manager always gets
		// scheduled promptly. On a control-plane node sitting at 85% CPU it did
		// not: the manager missed the 10s renew deadline, logged "leader
		// election lost" and exited 1 — seventeen times in four days. With a
		// single replica a longer lease costs nothing (no standby waits); with
		// two (charts/hearthrack/values-production.yaml) it is the failover time:
		// a standby takes over up to LeaseDuration + RetryPeriod after a crash.
		LeaseDuration: ptr.To(60 * time.Second),
		RenewDeadline: ptr.To(40 * time.Second),
		RetryPeriod:   ptr.To(10 * time.Second),
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "Failed to start manager")
		os.Exit(1)
	}

	// Built once and shared: the controller resolves spec.type through it on
	// every reconcile, and the webhook (when enabled) validates admission
	// against the same set, so the two can never disagree on what a valid
	// type is.
	inferenceProvider := inference.New(inferenceGPUMemoryMiB, mgr.GetClient(), mgr.GetAPIReader())
	serviceRegistry := provider.NewRegistry(
		inferenceProvider,
		postgres.New(mgr.GetClient()),
		cache.New(mgr.GetClient(), mgr.GetAPIReader()),
		objects.New(mgr.GetClient()),
	)

	// Before the first reconcile, so an instance never meets an empty catalog.
	// Direct reads and writes: the caches have not started, and no webhook
	// guards creating a model, so nothing here waits on this manager. A failure
	// must not take every other controller down: it costs inference alone, and
	// the runnable below tries again, with the webhooks up, until it passes.
	seedCtx, seedDone := context.WithTimeout(context.Background(), time.Minute)
	defer seedDone()
	if err := inference.SeedCatalog(seedCtx, mgr.GetClient(), mgr.GetAPIReader()); err != nil {
		setupLog.Error(err, "Failed to seed the inference catalog; retrying once started")
	}
	if err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		_ = wait.PollUntilContextCancel(ctx, 30*time.Second, true, func(ctx context.Context) (bool, error) {
			err := inference.SeedCatalog(ctx, mgr.GetClient(), mgr.GetAPIReader())
			if err != nil {
				setupLog.Error(err, "Failed to seed the inference catalog")
			}
			return err == nil, nil
		})
		return nil
	})); err != nil {
		setupLog.Error(err, "Failed to add the inference catalog seed")
		os.Exit(1)
	}

	// mgr.GetEventRecorderFor is deprecated in favour of GetEventRecorder, but
	// that method returns the newer events/v1 events.EventRecorder, whose
	// Eventf(regarding, related, eventtype, reason, action, note, args...)
	// signature and semantics differ from the record.EventRecorder.Event(...)
	// every reconciler's Recorder field and every controller test in this
	// package (via record.NewFakeRecorder) is written against. Migrating would
	// mean re-typing Recorder across all reconcilers, rewriting every
	// r.Recorder.Event(...) call site, and could change the events actually
	// emitted — a behaviour change several tests assert on. Deferring until
	// that migration is done deliberately, not as a side effect of a lint pass.
	if err := (&controller.FrameNodeReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorderFor("framenode"), //nolint:staticcheck
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "framenode")
		os.Exit(1)
	}
	if err := (&controller.FrameJobReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorderFor("framejob"), //nolint:staticcheck
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "framejob")
		os.Exit(1)
	}
	if err := (&controller.SchedulingPolicyReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorderFor("schedulingpolicy"), //nolint:staticcheck
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "schedulingpolicy")
		os.Exit(1)
	}
	if err := (&controller.FrameResourceQuotaReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorderFor("frameresourcequota"), //nolint:staticcheck
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "frameresourcequota")
		os.Exit(1)
	}
	if err := (&controller.NodeTuningReconciler{
		Client: mgr.GetClient(),
		// Uncached, on purpose: the drain lists the pods on one node by field
		// selector a handful of times per rollout, and serving that from the
		// cache would mean caching every pod in the cluster forever.
		APIReader: mgr.GetAPIReader(),
		Scheme:    mgr.GetScheme(),
		Recorder:  mgr.GetEventRecorderFor("nodetuning"), //nolint:staticcheck
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "nodetuning")
		os.Exit(1)
	}
	// The updater's own update: the updater asks, the operator applies it
	// (spec section 4.1). The updater runs in frame-system, next to the operator.
	if err := (&controller.FrameUpdateUpdaterReconciler{
		Client:    mgr.GetClient(),
		Namespace: "frame-system",
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "frameupdate-updater-self")
		os.Exit(1)
	}
	if err := (&controller.FrameMachineReconciler{
		Client:        mgr.GetClient(),
		Scheme:        mgr.GetScheme(),
		Recorder:      mgr.GetEventRecorderFor("framemachine"), //nolint:staticcheck
		NewClient:     controller.BuildRedfishClient,
		ProbeInterval: machineProbeInterval,
		Workers:       machineProbeWorkers,
		Alerts:        &alerting.Receiver{Client: mgr.GetClient(), Namespace: alertNamespace, Now: time.Now},
		PolicyReader:  mgr.GetAPIReader(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "framemachine")
		os.Exit(1)
	}
	if err := (&controller.ZFSScrubReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Scheme:    mgr.GetScheme(),
		Recorder:  mgr.GetEventRecorderFor("zfsscrub"), //nolint:staticcheck
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "zfsscrub")
		os.Exit(1)
	}
	// provisiondImages is both the ImageStore that builds/removes install
	// media and the ProgressReader that asks provisiond what an installation
	// has reported -- one HTTP client against frame-provisiond's build
	// listener, not two.
	//
	// No Client override here, deliberately: HTTPImageStore.client() returns
	// one *http.Client for all three methods, and Build's request waits on
	// synchronous ISO remastering (FetchBase's download on a cache miss,
	// then Remaster's xorriso extract/chmod/repack) -- minutes, not seconds.
	// A client-side Timeout here would abort every image build partway
	// through, failing every install in Preparing. Build/Remove stay bounded
	// by their own phase budgets (PhasePreparing/PhaseMediaAttached in
	// defaultPhaseTimeouts), which is correct for operations that legitimately
	// take minutes. Progress is bounded separately, in the controller itself
	// (reportInstallerLiveness's context.WithTimeout) -- see that comment for
	// why that one ceiling exists.
	provisiondImages := &provision.HTTPImageStore{
		BuildURL: provisiondBuildURL,
		MediaURL: provisiondMediaURL,
	}
	if err := (&controller.FrameInstallReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorderFor("frameinstall"), //nolint:staticcheck
		NewBMC:   controller.BuildRedfishBMC,
		Images:   provisiondImages,
		Progress: provisiondImages,
		// Passed separately from the ImageStore because the reconciler
		// refuses a FrameInstall in Pending on this value, before the BMC
		// is touched -- an ImageStore behind an interface cannot be asked
		// what it was configured with.
		ProvisiondMediaURL: provisiondMediaURL,
		SSH:                provision.NewSSHClient(),
		Nodes:              &controller.ClusterNodeChecker{Frame: mgr.GetClient()},
		// POD_NAMESPACE is the downward-API-injected namespace this pod
		// itself runs in (config/manager/manager.yaml,
		// charts/hearthrack/templates/deployment.yaml) -- there is no other
		// portable way for the process to learn it. Empty when unset (a
		// checkout that has not wired the env var yet), which
		// writeKubeconfigSecret already treats as "fall back to the
		// FrameInstall's own namespace".
		OperatorNamespace: os.Getenv("POD_NAMESPACE"),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "frameinstall")
		os.Exit(1)
	}
	if err := (&controller.FrameStorageReconciler{
		Client:       mgr.GetClient(),
		Scheme:       mgr.GetScheme(),
		CephHealth:   readCephHealth(mgr.GetClient()),
		CephCapacity: readCephCapacity(mgr.GetClient()),
		// Pools' min_size and CRUSH rule, OSDs' CRUSH weight: the ceph-mgr
		// dashboard API, read-only, with the account in the
		// frame-ceph-dashboard Secret of this namespace (NotConfigured until
		// it exists). One read per 5 minutes, shared by every entry.
		CephPlacement: cephPlacementReader(mgr, os.Getenv("POD_NAMESPACE")).Placement,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "framestorage")
		os.Exit(1)
	}
	if err := (&controller.FrameDiskClaimReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		// The real Wiper — the one that runs sgdisk/ceph-volume against a
		// node — is a separate, human-supervised step against a chosen
		// machine and is not part of this build. Wiring an
		// unconfiguredWiper here means a FrameDiskClaim created against
		// this deployment never reaches a nil-pointer panic and never
		// silently does nothing: it requeues with this error in the
		// manager's log on every retry — it does not reach a phase on the
		// object, clean or otherwise.
		Wiper: &unconfiguredWiper{},
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "framediskclaim")
		os.Exit(1)
	}
	// The OSD replacement writes to Ceph with the operator account (Secret
	// frame-ceph-operator in this namespace), never the console's read-only
	// one; logins of both go through the same write-ahead gate.
	osdOps := &cephmgr.OperatorProvider{Load: cephmgr.OperatorSecretLoader(mgr.GetAPIReader(), os.Getenv("POD_NAMESPACE"))}
	if ns := os.Getenv("POD_NAMESPACE"); ns != "" {
		osdOps.Gate = &cephmgr.SecretLoginGate{Reader: mgr.GetAPIReader(), Writer: mgr.GetClient(), Namespace: ns}
	}
	if err := (&controller.FrameOSDReplacementReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		Ceph: func(ctx context.Context) (controller.CephOperator, error) {
			op, err := osdOps.Get(ctx)
			if err != nil {
				return nil, err
			}
			return op, nil
		},
		RookNamespace:   cephClusterNamespace,
		CephClusterName: cephClusterName,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "frameosdreplacement")
		os.Exit(1)
	}
	// Everyday Ceph gestures (in, out, restart, scrub, flags for a while)
	// go through the same operator account.
	if err := (&controller.FrameCephActionReconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		APIReader: mgr.GetAPIReader(),
		Ceph: func(ctx context.Context) (controller.CephActionOperator, error) {
			op, err := osdOps.Get(ctx)
			if err != nil {
				return nil, err
			}
			return op, nil
		},
		RookNamespace: cephClusterNamespace,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "framecephaction")
		os.Exit(1)
	}
	if os.Getenv(enableWebhooksEnv) != webhooksDisabled {
		if err := webhookv1beta1.SetupFrameNodeWebhookWithManager(mgr); err != nil {
			setupLog.Error(err, "Failed to create webhook", "webhook", "FrameNode")
			os.Exit(1)
		}
	}
	if os.Getenv(enableWebhooksEnv) != webhooksDisabled {
		if err := webhookv1beta1.SetupFrameJobWebhookWithManager(mgr); err != nil {
			setupLog.Error(err, "Failed to create webhook", "webhook", "FrameJob")
			os.Exit(1)
		}
	}
	if os.Getenv(enableWebhooksEnv) != webhooksDisabled {
		if err := webhookv1beta1.SetupSchedulingPolicyWebhookWithManager(mgr); err != nil {
			setupLog.Error(err, "Failed to create webhook", "webhook", "SchedulingPolicy")
			os.Exit(1)
		}
	}
	if os.Getenv(enableWebhooksEnv) != webhooksDisabled {
		if err := webhookv1beta1.SetupFrameUserWebhookWithManager(mgr); err != nil {
			setupLog.Error(err, "Failed to create webhook", "webhook", "FrameUser")
			os.Exit(1)
		}
	}
	if os.Getenv(enableWebhooksEnv) != webhooksDisabled {
		if err := webhookv1beta1.SetupFrameResourceQuotaWebhookWithManager(mgr); err != nil {
			setupLog.Error(err, "Failed to create webhook", "webhook", "FrameResourceQuota")
			os.Exit(1)
		}
	}
	if os.Getenv(enableWebhooksEnv) != webhooksDisabled {
		if err := webhookv1beta1.SetupFrameStorageWebhookWithManager(mgr); err != nil {
			setupLog.Error(err, "Failed to create webhook", "webhook", "FrameStorage")
			os.Exit(1)
		}
	}
	if os.Getenv(enableWebhooksEnv) != webhooksDisabled {
		if err := webhookcorev1.SetupPVCWebhookWithManager(mgr); err != nil {
			setupLog.Error(err, "Failed to create webhook", "webhook", "PersistentVolumeClaim")
			os.Exit(1)
		}
	}
	if err := (&servicescontroller.FrameServiceReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorderFor("services-frameservice"), //nolint:staticcheck
		Registry: serviceRegistry,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "services-frameservice")
		os.Exit(1)
	}
	if os.Getenv(enableWebhooksEnv) != webhooksDisabled {
		if err := webhookservicesv1beta1.SetupInferenceModelWebhookWithManager(mgr, inferenceProvider); err != nil {
			setupLog.Error(err, "Failed to create webhook", "webhook", "InferenceModel")
			os.Exit(1)
		}
		if err := webhookservicesv1beta1.SetupFrameServiceWebhookWithManager(mgr, serviceRegistry); err != nil {
			setupLog.Error(err, "Failed to create webhook", "webhook", "FrameService")
			os.Exit(1)
		}
	}
	// +kubebuilder:scaffold:builder

	if err := (&alerting.RelayReconciler{
		Client: mgr.GetClient(), TokenReader: mgr.GetAPIReader(), Namespace: alertNamespace,
		Sender: alerting.NewSender(), Retention: time.Duration(alertRetentionDays) * 24 * time.Hour, Now: time.Now,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "framealert-relay")
		os.Exit(1)
	}
	if err := (&alerting.SubscriptionStatusReconciler{
		Client: mgr.GetClient(), Namespace: alertNamespace, Now: time.Now,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "framealertsubscription-status")
		os.Exit(1)
	}
	if alertReceiverAddr != "0" {
		if err := mgr.Add(&alerting.Receiver{
			Client: mgr.GetClient(), TokenReader: mgr.GetAPIReader(), Namespace: alertNamespace,
			TokenSecret: alertTokenSecret, Addr: alertReceiverAddr, Now: time.Now,
			Log: ctrl.Log.WithName("alert-receiver"),
		}); err != nil {
			setupLog.Error(err, "Failed to add the alert receiver")
			os.Exit(1)
		}
		if alertmanagerURL != "" {
			if err := mgr.Add(&alerting.StaleResolver{
				Client: mgr.GetClient(), Namespace: alertNamespace, URL: alertmanagerURL,
				Now: time.Now, Log: ctrl.Log.WithName("alert-resolver"),
			}); err != nil {
				setupLog.Error(err, "Failed to add the stale alert check")
				os.Exit(1)
			}
		}
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("Starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "Failed to run manager")
		os.Exit(1)
	}
}
