// Package postgres provides HearthService type "postgres": a Zalando
// postgres-operator cluster, created by Hearthrack or adopted from whoever rendered
// it before.
//
// The operator runs the database; this provider only writes its CR. The rules
// come from a CR that was once pruned by accident and took the database with
// it:
//
//   - A cluster is never recreated. Creation takes an explicit create=true,
//     which stays set, for a HearthService that never served, on a name with no data
//     volume left. Anything else degrades and waits for a person: a new CR
//     under that name would come up without its users, its patroni settings or
//     its data, at the consumers' address.
//   - A cluster that exists is never claimed by accident. It takes adoptUID,
//     the UID of the very object, read by whoever decided, and that UID is
//     compared on every pass: a CR restored from a backup carries the label but
//     not the UID, and whoever restored it has to say so.
//   - Nothing about an existing cluster is rewritten but what can safely move:
//     instances, volume size, placement. The other settings are compared, and
//     a difference writes nothing at all (SpecDrift). On the adoption pass the
//     movable settings are compared too, so an adoption writes no spec.
//   - The CR and the bucket claim are data, so they carry no owner reference
//     and are not listed in status.provisioned: deletionPolicy never reaches
//     them, and the manager holds no delete verb on either. Deleting a database
//     is a deliberate kubectl delete, which the operator's own delete
//     annotations then gate.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/scheduling"
	"github.com/hearthrack/hearthrack/internal/services/provider"
	"github.com/hearthrack/hearthrack/internal/services/provider/bucketclaim"
)

// The operator's CR is written as unstructured: this reads a handful of fields
// and a vendored API would tie Hearthrack's go.mod to the operator's release.
// Unstructured reads also bypass the manager's cache, so a named Get costs no
// cluster-wide informer and the grant stays get, create, patch.
//
// +kubebuilder:rbac:groups=acid.zalan.do,resources=postgresqls,verbs=get;create;patch
// objectbucketclaims: get, create, patch, granted by the bucketclaim package's marker.
// persistentvolumeclaims: get, granted by the HearthService controller's marker.
// +kubebuilder:rbac:groups="",resources=pods,verbs=list

var (
	clusterGVK = schema.GroupVersionKind{Group: "acid.zalan.do", Version: "v1", Kind: "postgresql"}
)

const (
	// OwnerLabel marks a cluster as this HearthService's. It is set on creation
	// or adoption, and only there.
	OwnerLabel = bucketclaim.OwnerLabel
	// ClaimedUIDAnnotation is the UID the claim was made on. A CR restored from
	// a backup brings the label back under a new UID: the two together, not the
	// label, are what says this object was claimed.
	ClaimedUIDAnnotation = "services.hearthrack.com/claimed-uid"
	// keepAnnotation keeps the object through a Helm prune or uninstall, for a
	// CR some chart rendered before Hearthrack took it over.
	keepAnnotation = bucketclaim.KeepAnnotation
	keepValue      = bucketclaim.KeepValue

	defaultVersion       = "18"
	defaultRetentionDays = "14"
	// region is required by the S3 SDK and ignored by Ceph RGW.
	walRegion        = "us-east-1"
	clusterNameLabel = "cluster-name"
	hostnameLabel    = "kubernetes.io/hostname"
	roleLabel        = "spilo-role" // the operator's default pod_role_label
	port             = 5432
	runningStatus    = "Running"
)

// Degrade reasons, all of which wait for a person.
const (
	ReasonOperatorMissing = "OperatorMissing"
	ReasonInvalidName     = "InvalidName"
	ReasonAdoptionMissing = "AdoptionTargetMissing"
	ReasonInstanceLost    = "InstanceLost"
	ReasonClusterMissing  = "ClusterMissing"
	ReasonNotOwned        = "ClusterNotOwned"
	ReasonSpecDrift       = "SpecDrift"
	ReasonVolumeShrink    = "VolumeShrinkRefused"
	ReasonProvisioning    = "Provisioning"
	ReasonNotRunning      = "ClusterNotRunning"
	ReasonRunning         = "Running"
)

// Provider implements provider.Provisioner.
type Provider struct {
	client client.Client
}

// New builds the provider.
func New(c client.Client) *Provider { return &Provider{client: c} }

// Type is the spec.type value.
func (p *Provider) Type() string { return "postgres" }

// ParameterSchema is what the webhook enforces.
func (p *Provider) ParameterSchema() *provider.Schema {
	return &apiextensionsv1.JSONSchemaProps{
		Type:     "object",
		Required: []string{"instances", "volumeSize"},
		Properties: map[string]apiextensionsv1.JSONSchemaProps{
			"instances": {
				Type:        "string",
				Description: "Postgres pods, primary included. Above one, Patroni fails over between them.",
				Pattern:     `^[1-9]$`,
			},
			"volumeSize": {
				Type:        "string",
				Description: "Size of each instance's volume. Can grow, never shrink.",
				Pattern:     `^[1-9][0-9]*(Mi|Gi|Ti)$`,
			},
			"storageClass": {
				Type:        "string",
				Description: "StorageClass of the volumes. Fixed once the cluster exists; empty is the cluster default.",
				Pattern:     `^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`,
			},
			"postgresVersion": {
				Type:        "string",
				Description: "Postgres major version. Fixed once the cluster exists. Defaults to " + defaultVersion + ".",
				Pattern:     `^[0-9]{2}$`,
			},
			"database": {
				Type:        "string",
				Description: "Database to create. Fixed once the cluster exists. Defaults to the team, the name before the first dash.",
				Pattern:     `^[a-z_][a-z0-9_]*$`,
			},
			"owner": {
				Type:        "string",
				Description: "Role owning the database, and the one the binding carries. Fixed once the cluster exists. Defaults to the team.",
				Pattern:     `^[a-z_][a-z0-9_]*$`,
			},
			"nodes": {
				Type: "string",
				Description: "Comma-separated node names the instances may run on, replacing any node affinity. " +
					"Empty leaves placement alone. Moving it restarts the pods.",
				Pattern: `^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(,[a-z0-9]([-a-z0-9.]*[a-z0-9])?)*$`,
			},
			"walBucketClaim": {
				Type: "string",
				Description: "ObjectBucketClaim holding WAL-G's archive, created if it does not exist. " +
					"Empty means no archiving. Fixed once the cluster exists.",
				Pattern: `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`,
			},
			"walEndpoint": {
				Type:        "string",
				Description: "S3 endpoint of that bucket. Required with walBucketClaim. Fixed once the cluster exists.",
				Pattern:     `^https?://[^ ]+$`,
			},
			"walRetentionDays": {
				Type:        "string",
				Description: "Base backups and days kept by WAL-G. Fixed once the cluster exists. Defaults to " + defaultRetentionDays + ".",
				Pattern:     `^[1-9][0-9]*$`,
			},
			"adoptUID": {
				Type:        "string",
				Description: "UID of an existing cluster to take over, compared on every pass. Excludes create.",
				Pattern:     `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`,
			},
			"create": {
				Type:        "string",
				Description: "true creates the cluster if this HearthService never had one. Without it, nothing is ever created.",
				Enum:        []apiextensionsv1.JSON{{Raw: []byte(`"true"`)}},
			},
			"binding": {
				Type: "string",
				Description: "none publishes no credentials Secret, for consumers reading the operator's own: " +
					"the manager then needs no write on Secrets in the namespace.",
				Enum: []apiextensionsv1.JSON{{Raw: []byte(`"none"`)}},
			},
		},
	}
}

// Size checks what the schema's patterns cannot. A database's footprint is the
// operator's defaults or the CR's own, so none is reported.
func (p *Provider) Size(params map[string]string) (provider.Sizing, error) {
	if params["walBucketClaim"] != "" && params["walEndpoint"] == "" {
		return provider.Sizing{}, errors.New("walBucketClaim needs walEndpoint")
	}
	if params["adoptUID"] != "" && params["create"] != "" {
		return provider.Sizing{}, errors.New("adoptUID and create exclude each other")
	}
	if n, nodes := params["instances"], params["nodes"]; nodes != "" {
		if want, _ := strconv.Atoi(n); want > len(strings.Split(nodes, ",")) {
			return provider.Sizing{}, fmt.Errorf(
				"%s instances spread one per node cannot fit on the %d listed", n, len(strings.Split(nodes, ",")))
		}
	}
	return provider.Sizing{}, nil
}

// settings is the parameters with their defaults resolved.
type settings struct {
	team, version, database, owner, storageClass string
	instances                                    int64
	volumeSize                                   string
	nodes                                        []string
	walClaim, walEndpoint, walRetention          string
	adoptUID                                     string
	create, noBinding                            bool
}

func settingsOf(svc *servicesv1beta1.HearthService) (settings, bool) {
	params := provider.Params(svc.Spec.Parameters)
	team, _, ok := strings.Cut(svc.Name, "-")
	if !ok {
		return settings{}, false
	}
	or := func(key, fallback string) string {
		if v := params[key]; v != "" {
			return v
		}
		return fallback
	}
	s := settings{
		team:         team,
		version:      or("postgresVersion", defaultVersion),
		database:     or("database", team),
		owner:        or("owner", team),
		storageClass: params["storageClass"],
		volumeSize:   params["volumeSize"],
		walClaim:     params["walBucketClaim"],
		walEndpoint:  params["walEndpoint"],
		walRetention: or("walRetentionDays", defaultRetentionDays),
		adoptUID:     params["adoptUID"],
		create:       params["create"] == "true",
		noBinding:    params["binding"] == "none",
	}
	n, err := strconv.ParseInt(params["instances"], 10, 64)
	if err != nil || n < 1 {
		return settings{}, false
	}
	s.instances = n
	if params["nodes"] != "" {
		s.nodes = strings.Split(params["nodes"], ",")
	}
	return s, true
}

func degraded(reason, format string, args ...any) provider.Result {
	return provider.Result{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// Reconcile converges the cluster, or says why it will not.
func (p *Provider) Reconcile(ctx context.Context, svc *servicesv1beta1.HearthService) (provider.Result, error) {
	s, ok := settingsOf(svc)
	if !ok {
		return degraded(ReasonInvalidName,
			"the operator needs a name of the form <team>-<cluster> and at least one instance: %q does not give them", svc.Name), nil
	}

	cr := newObject(clusterGVK, svc)
	err := p.client.Get(ctx, client.ObjectKeyFromObject(cr), cr)
	switch {
	case meta.IsNoMatchError(err):
		return degraded(ReasonOperatorMissing, "the postgresql CRD is not installed: no operator to run this cluster"), nil
	case apierrors.IsNotFound(err):
		return p.reconcileAbsent(ctx, svc, s)
	case err != nil:
		return provider.Result{}, fmt.Errorf("reading the cluster: %w", err)
	}

	claimed := cr.GetLabels()[OwnerLabel] == svc.Name && cr.GetAnnotations()[ClaimedUIDAnnotation] == string(cr.GetUID())
	owned := s.adoptUID == string(cr.GetUID()) || (s.adoptUID == "" && s.create && claimed)
	if !owned {
		return degraded(ReasonNotOwned,
			"a cluster %s exists (UID %s) and this HearthService does not claim it: set adoptUID to take it over",
			cr.GetName(), cr.GetUID()), nil
	}
	drift := driftOf(cr, s)
	if !claimed {
		drift = append(drift, movedOf(cr, s)...)
	}
	if len(drift) > 0 {
		return degraded(ReasonSpecDrift, "nothing written: the parameters do not describe the cluster: %s",
			strings.Join(drift, "; ")), nil
	}
	if !claimed || cr.GetAnnotations()[keepAnnotation] != keepValue {
		if err := p.claim(ctx, cr, svc); err != nil {
			return provider.Result{}, err
		}
	}
	if s.walClaim != "" {
		if res, stop, err := p.keepBucket(ctx, svc, s.walClaim); stop || err != nil {
			return res, err
		}
	}

	if res, stop, err := p.converge(ctx, cr, s); stop || err != nil {
		return res, err
	}

	status, _, _ := unstructured.NestedString(cr.Object, "status", "PostgresClusterStatus")
	if status != runningStatus {
		return degraded(ReasonNotRunning, "the operator reports cluster %s as %q", cr.GetName(), status), nil
	}
	return provider.Result{Ready: true, Reason: ReasonRunning, Message: fmt.Sprintf("cluster %s running", cr.GetName())}, nil
}

// reconcileAbsent creates the cluster if this HearthService never had one.
func (p *Provider) reconcileAbsent(ctx context.Context, svc *servicesv1beta1.HearthService, s settings) (provider.Result, error) {
	if s.adoptUID != "" {
		return degraded(ReasonAdoptionMissing, "cluster %s (UID %s) does not exist: nothing created", svc.Name, s.adoptUID), nil
	}
	if !s.create {
		return degraded(ReasonClusterMissing, "cluster %s does not exist, and create is not set: nothing created", svc.Name), nil
	}
	if svc.Status.Binding.Endpoint != "" {
		return degraded(ReasonInstanceLost,
			"cluster %s was serving and has disappeared: not recreated, a new one would be empty; restore it", svc.Name), nil
	}
	// The operator keeps volumes when a CR goes, and a new CR would mount them.
	pvc := &unstructured.Unstructured{}
	pvc.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("PersistentVolumeClaim"))
	err := p.client.Get(ctx, client.ObjectKey{Namespace: svc.Namespace, Name: "pgdata-" + svc.Name + "-0"}, pvc)
	if err == nil {
		return degraded(ReasonInstanceLost, "the volume of a cluster %s is still there: not recreated; restore it", svc.Name), nil
	}
	if !apierrors.IsNotFound(err) {
		return provider.Result{}, fmt.Errorf("checking for a leftover volume: %w", err)
	}
	if s.walClaim != "" {
		if err := p.ensureBucket(ctx, svc, s.walClaim); err != nil {
			return provider.Result{}, err
		}
	}
	cr := newObject(clusterGVK, svc)
	cr.SetLabels(map[string]string{OwnerLabel: svc.Name})
	cr.SetAnnotations(map[string]string{keepAnnotation: keepValue})
	cr.Object["spec"] = newSpec(svc, s)
	if err := p.client.Create(ctx, cr); err != nil {
		return provider.Result{}, fmt.Errorf("creating the cluster: %w", err)
	}
	if err := p.claim(ctx, cr, svc); err != nil {
		return provider.Result{}, err
	}
	return degraded(ReasonProvisioning, "cluster %s created, waiting for the operator", cr.GetName()), nil
}

func newObject(gvk schema.GroupVersionKind, svc *servicesv1beta1.HearthService) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	u.SetName(svc.Name)
	u.SetNamespace(svc.Namespace)
	return u
}

func newSpec(svc *servicesv1beta1.HearthService, s settings) map[string]any {
	volume := map[string]any{"size": s.volumeSize}
	if s.storageClass != "" {
		volume["storageClass"] = s.storageClass
	}
	spec := map[string]any{
		"teamId":            s.team,
		"numberOfInstances": s.instances,
		"postgresql":        map[string]any{"version": s.version},
		"volume":            volume,
		"users":             map[string]any{s.owner: []any{"createdb"}},
		"databases":         map[string]any{s.database: s.owner},
	}
	if class := scheduling.PriorityClassForServiceClass(string(svc.Spec.ServiceClass)); class != "" {
		spec["podPriorityClassName"] = class
	}
	maps.Copy(spec, placement(svc.Name, s))
	if s.walClaim != "" {
		spec["env"] = walEnv(s)
	}
	return spec
}

// placement is the part of the spec the nodes and instances parameters own.
//
// The spread's labelSelector looks redundant and is not: the operator sets it
// on a loop copy (generateTopologySpreadConstraints, v2.0.0), so one left out
// selects no pod and spreads nothing.
func placement(cluster string, s settings) map[string]any {
	out := map[string]any{}
	if len(s.nodes) > 0 {
		values := make([]any, 0, len(s.nodes))
		for _, n := range s.nodes {
			values = append(values, n)
		}
		out["nodeAffinity"] = map[string]any{
			"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{
				"nodeSelectorTerms": []any{map[string]any{
					"matchExpressions": []any{map[string]any{
						"key": hostnameLabel, "operator": "In", "values": values,
					}},
				}},
			},
		}
	}
	if s.instances > 1 {
		out["topologySpreadConstraints"] = []any{map[string]any{
			"maxSkew":           int64(1),
			"topologyKey":       hostnameLabel,
			"whenUnsatisfiable": "DoNotSchedule",
			"labelSelector":     map[string]any{"matchLabels": map[string]any{clusterNameLabel: cluster}},
		}}
	}
	return out
}

// walEnv is Spilo's own WAL-G switch: WAL_S3_BUCKET alone makes it compute
// archive_command. WALG_DISABLE_S3_SSE is required against Ceph RGW, which
// refuses the encryption header wal-g sends by default on a custom endpoint,
// and Spilo's automatic default for it is a no-op in spilo-18:4.1-p2.
func walEnv(s settings) []any {
	fromSecret := func(key string) map[string]any {
		return map[string]any{"name": key, "valueFrom": map[string]any{
			"secretKeyRef": map[string]any{"name": s.walClaim, "key": key},
		}}
	}
	plain := func(name, value string) map[string]any { return map[string]any{"name": name, "value": value} }
	return []any{
		map[string]any{"name": "WAL_S3_BUCKET", "valueFrom": map[string]any{
			"configMapKeyRef": map[string]any{"name": s.walClaim, "key": "BUCKET_NAME"},
		}},
		fromSecret("AWS_ACCESS_KEY_ID"),
		fromSecret("AWS_SECRET_ACCESS_KEY"),
		plain("AWS_ENDPOINT", s.walEndpoint),
		plain("AWS_REGION", walRegion),
		plain("WALG_DISABLE_S3_SSE", "true"),
		plain("BACKUP_NUM_TO_RETAIN", s.walRetention),
	}
}

// driftOf lists every fixed setting the parameters state differently from the
// cluster.
func driftOf(cr *unstructured.Unstructured, s settings) []string {
	str := func(fields ...string) string {
		v, _, _ := unstructured.NestedString(cr.Object, append([]string{"spec"}, fields...)...)
		return v
	}
	var out []string
	check := func(name, want, live string) {
		if want != live {
			out = append(out, fmt.Sprintf("%s is %q, the cluster has %q", name, want, live))
		}
	}
	check("team", s.team, str("teamId"))
	check("postgresVersion", s.version, str("postgresql", "version"))
	check("storageClass", s.storageClass, str("volume", "storageClass"))
	check("database owner", s.owner, str("databases", s.database))
	if users, _, _ := unstructured.NestedMap(cr.Object, "spec", "users"); users[s.owner] == nil {
		out = append(out, fmt.Sprintf("owner %q is not a user of the cluster", s.owner))
	}

	claim, endpoint, retention := liveWAL(cr)
	check("walBucketClaim", s.walClaim, claim)
	if s.walClaim != "" {
		check("walEndpoint", s.walEndpoint, endpoint)
		check("walRetentionDays", s.walRetention, retention)
	}
	return out
}

// movedOf lists the settings that may move later but not on the pass that
// adopts: an adoption is checked by its generation, and must write no spec.
func movedOf(cr *unstructured.Unstructured, s settings) []string {
	var out []string
	if n, _, _ := unstructured.NestedInt64(cr.Object, "spec", "numberOfInstances"); n != s.instances {
		out = append(out, fmt.Sprintf("instances is %d, the cluster has %d", s.instances, n))
	}
	size, _, _ := unstructured.NestedString(cr.Object, "spec", "volume", "size")
	if live, err := resource.ParseQuantity(size); err != nil || live.Cmp(resource.MustParse(s.volumeSize)) != 0 {
		out = append(out, fmt.Sprintf("volumeSize is %s, the cluster has %q", s.volumeSize, size))
	}
	if len(s.nodes) > 0 {
		out = append(out, "nodes is set: placement moves after the adoption, not with it")
	}
	return out
}

func liveWAL(cr *unstructured.Unstructured) (claim, endpoint, retention string) {
	env, _, _ := unstructured.NestedSlice(cr.Object, "spec", "env")
	for _, e := range env {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		value, _ := m["value"].(string)
		switch m["name"] {
		case "WAL_S3_BUCKET":
			claim, _, _ = unstructured.NestedString(m, "valueFrom", "configMapKeyRef", "name")
		case "AWS_ENDPOINT":
			endpoint = value
		case "BACKUP_NUM_TO_RETAIN":
			retention = value
		}
	}
	return claim, endpoint, retention
}

// converge writes what may move, and only what differs: an unchanged cluster
// sees no write, which is what lets an adoption be checked by its generation.
func (p *Provider) converge(ctx context.Context, cr *unstructured.Unstructured, s settings) (provider.Result, bool, error) {
	liveSize, _, _ := unstructured.NestedString(cr.Object, "spec", "volume", "size")
	live, err := resource.ParseQuantity(liveSize)
	if err != nil {
		return provider.Result{}, false, fmt.Errorf("the cluster's volume size %q: %w", liveSize, err)
	}
	want := resource.MustParse(s.volumeSize)
	if want.Cmp(live) < 0 {
		return degraded(ReasonVolumeShrink, "volumeSize %s is under the cluster's %s: a volume cannot shrink", s.volumeSize, liveSize), true, nil
	}

	spec := map[string]any{}
	if want.Cmp(live) > 0 {
		spec["volume"] = map[string]any{"size": s.volumeSize}
	}
	if n, _, _ := unstructured.NestedInt64(cr.Object, "spec", "numberOfInstances"); n != s.instances {
		spec["numberOfInstances"] = s.instances
	}
	moved := map[string]any{}
	for k, v := range placement(cr.GetName(), s) {
		if live, _, _ := unstructured.NestedFieldNoCopy(cr.Object, "spec", k); !reflect.DeepEqual(live, v) {
			moved[k] = v
		}
	}
	// The operator (v2.0.0 syncStatefulSet) rolls a changed pod template over
	// the pods it listed before scaling: with only the primary listed, it
	// deletes it with no replica to switch over to. Placement waits for the
	// count to be the cluster's and a running replica beside the primary.
	var deferred []string
	if len(moved) > 0 {
		_, scaling := spec["numberOfInstances"]
		ready, err := p.hasRunningReplica(ctx, cr.GetNamespace(), cr.GetName(), s.instances)
		if err != nil {
			return provider.Result{}, false, err
		}
		if scaling || !ready {
			deferred = slices.Sorted(maps.Keys(moved))
		} else {
			maps.Copy(spec, moved)
		}
	}
	if len(spec) == 0 && len(deferred) == 0 {
		return provider.Result{}, false, nil
	}
	if len(spec) == 0 {
		return degraded(ReasonProvisioning, "cluster %s: %s deferred until a replica runs beside the primary, so the operator can switch over before it restarts the primary",
			cr.GetName(), strings.Join(deferred, ", ")), true, nil
	}
	if err := p.merge(ctx, cr, map[string]any{"spec": spec}); err != nil {
		return provider.Result{}, false, fmt.Errorf("updating the cluster: %w", err)
	}
	names := make([]string, 0, len(spec))
	for k := range spec {
		names = append(names, k)
	}
	slices.Sort(names)
	msg := fmt.Sprintf("cluster %s updated (%s), waiting for the operator", cr.GetName(), strings.Join(names, ", "))
	if len(deferred) > 0 {
		msg += fmt.Sprintf("; %s deferred until a replica runs beside the primary", strings.Join(deferred, ", "))
	}
	return degraded(ReasonProvisioning, "%s", msg), true, nil
}

// hasRunningReplica says whether the operator would find a replica to switch
// over to: a running pod labelled replica, and a distinct one labelled master.
// By role, not by name: after a failover the primary can be any ordinal. A
// single instance has none to wait for: moving its placement restarts it, as
// the nodes parameter says.
func (p *Provider) hasRunningReplica(ctx context.Context, namespace, cluster string, instances int64) (bool, error) {
	if instances == 1 {
		return true, nil
	}
	pods := &unstructured.UnstructuredList{}
	pods.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("PodList"))
	if err := p.client.List(ctx, pods, client.InNamespace(namespace), client.MatchingLabels{clusterNameLabel: cluster}); err != nil {
		return false, fmt.Errorf("listing the cluster's pods: %w", err)
	}
	roles := map[string]bool{}
	for _, pod := range pods.Items {
		if phase, _, _ := unstructured.NestedString(pod.Object, "status", "phase"); phase == string(corev1.PodRunning) {
			roles[pod.GetLabels()[roleLabel]] = true
		}
	}
	return roles["master"] && roles["replica"], nil
}

// claim marks the cluster as this HearthService's. Metadata only: the operator
// does not react to it and the generation does not move.
func (p *Provider) claim(ctx context.Context, cr *unstructured.Unstructured, svc *servicesv1beta1.HearthService) error {
	err := p.merge(ctx, cr, map[string]any{"metadata": map[string]any{
		"labels": map[string]any{OwnerLabel: svc.Name},
		"annotations": map[string]any{
			keepAnnotation:       keepValue,
			ClaimedUIDAnnotation: string(cr.GetUID()),
		},
	}})
	if err != nil {
		return fmt.Errorf("claiming the cluster: %w", err)
	}
	return nil
}

func (p *Provider) merge(ctx context.Context, obj *unstructured.Unstructured, body map[string]any) error {
	return bucketclaim.Merge(ctx, p.client, obj, body)
}

// ensureBucket creates the claim the archive needs, if it is not there.
func (p *Provider) ensureBucket(ctx context.Context, svc *servicesv1beta1.HearthService, name string) error {
	_, err := bucketclaim.Ensure(ctx, p.client, svc, name, name)
	return err
}

// keepBucket marks the claim behind the archive: its storage class deletes the
// bucket with the claim. One claimed by another HearthService is not taken.
func (p *Provider) keepBucket(ctx context.Context, svc *servicesv1beta1.HearthService, name string) (provider.Result, bool, error) {
	owner, err := bucketclaim.Keep(ctx, p.client, svc, name)
	if err != nil {
		return provider.Result{}, false, fmt.Errorf("WAL bucket claim %s: %w", name, err)
	}
	if owner != "" {
		return degraded(ReasonNotOwned, "WAL bucket claim %s belongs to HearthService %s", name, owner), true, nil
	}
	return provider.Result{}, false, nil
}

// Bind hands consumers the address and the owner's credentials, read from the
// Secret the operator maintains.
func (p *Provider) Bind(ctx context.Context, svc *servicesv1beta1.HearthService) (provider.Binding, error) {
	s, ok := settingsOf(svc)
	if !ok {
		return provider.Binding{}, fmt.Errorf("invalid name %q", svc.Name)
	}
	host := fmt.Sprintf("%s.%s.svc", svc.Name, svc.Namespace)
	endpoint := fmt.Sprintf("%s:%d", host, port)
	if s.noBinding {
		return provider.Binding{Endpoint: endpoint, None: true}, nil
	}
	var secret corev1.Secret
	key := client.ObjectKey{Namespace: svc.Namespace, Name: fmt.Sprintf("%s.%s.credentials.postgresql.acid.zalan.do", s.owner, svc.Name)}
	if err := p.client.Get(ctx, key, &secret); err != nil {
		if apierrors.IsForbidden(err) {
			return provider.Binding{}, &provider.SecretAccessForbidden{Namespace: svc.Namespace, Action: "read"}
		}
		return provider.Binding{}, fmt.Errorf("reading the operator's credentials: %w", err)
	}
	return provider.Binding{
		Endpoint: endpoint,
		Data: map[string][]byte{
			"host":     []byte(host),
			"port":     []byte(strconv.Itoa(port)),
			"database": []byte(s.database),
			"username": secret.Data["username"],
			"password": secret.Data["password"],
		},
	}, nil
}

var _ provider.Provisioner = (*Provider)(nil)
