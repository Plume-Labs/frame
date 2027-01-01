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

package controller

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	"github.com/hearthrack/hearthrack/internal/provision"
)

// hearthInstallFinalizer blocks deletion of a HearthInstall while its machine
// may still carry attached media and a boot override. Without it, deleting
// the object mid-flight strands the hardware in that state with nothing
// left in the cluster that knows to eject it (design §10).
const hearthInstallFinalizer = "hearthrack.com/hearthinstall"

// hearthInstallControllerUser is HearthTaskSpec.User for the two audit
// entries this controller writes itself, rather than through the UI proxy's
// TaskRecorder: creating a HearthInstall and reaching a terminal phase are
// controller-driven facts, not HTTP requests carrying a Hearthrack identity.
// HearthTaskSpec.User has MinLength=1, so an audit entry needs a name for
// this actor even though no human or HearthUser is behind it; the
// system:-prefixed shape follows Kubernetes' own convention for a
// non-human identity.
const hearthInstallControllerUser = "system:controller:hearthinstall"

// defaultPhaseTimeouts and defaultPoll are the budgets provision.Install
// runs against when the reconciler's own fields are left unset. Every phase
// in provision.requiredPhaseTimeouts needs an entry, or Install refuses the
// spec before it ever reaches the machine (install.go's validateOptions).
var defaultPhaseTimeouts = map[provision.Phase]time.Duration{
	provision.PhasePending: 30 * time.Second,
	// Preparing is still PROVISIONAL: it includes the first ~4 GB base
	// download, whose time is the archive mirror's, and no install has timed
	// it end to end yet.
	provision.PhasePreparing:     30 * time.Minute,
	provision.PhaseMediaAttached: 2 * time.Minute,
	// Installing is set from the first install timed on hardware (an HPE
	// ML350 Gen9 behind an iLO 4, Ubuntu 24.04 server ISO): live system up
	// to the reboot into the installed one took 55 minutes -- extraction of
	// the squashfs over virtual media 8 min, curthooks 30 min, postinstall
	// with `updates: security` 6 min -- plus a server POST on each side.
	// That install passed under a budget raised to 60 minutes; the former
	// 45-minute default would most likely have failed it. 90 minutes leaves
	// room for a slower archive mirror, which dominates curthooks and
	// `updates: security`. A dead installer is still reported early through
	// the InstallerResponding condition; this budget only bounds how long a
	// silent one is waited for.
	provision.PhaseInstalling: 90 * time.Minute,
	provision.PhaseJoining:    5 * time.Minute,
	provision.PhaseReady:      5 * time.Minute,
}

const defaultPoll = 5 * time.Second

// beaconLostAfter is how long without a beacon before the installer is
// called unresponsive. The machine sends every 15 seconds, so this is four
// missed sends.
//
// Not one or two: the machine is mid-installation on a network Hearthrack just
// reconfigured under it, and the cost of calling a live installer dead is an
// operator sent to a machine that needed nothing. It is a guess with a
// reason, and the first number to revisit once real installs have run.
const beaconLostAfter = 60 * time.Second

// installerRespondingCondition turns what provisiond reported into the one
// condition an operator reads. It is a pure function of its arguments --
// no client, no clock of its own -- because its whole job is a judgment that
// must be testable at every boundary without standing up a cluster.
//
// everKnown is whether *this* installation has previously been reported
// known == true, remembered by the caller across calls (see the
// reconciler's seenBeacon field). It exists to tell a provisiond restart
// apart from a genuinely silent machine: both produce known == false, but
// only the restart follows a call that once had known == true. Design §6/§7
// says the two must never be conflated -- one says the machine is silent,
// the other says Hearthrack cannot hear -- and an empty in-memory store cannot
// tell them apart on its own; only the caller's memory of "have I seen this
// one before" can.
//
// It returns a condition and nothing else. It cannot fail an install, end a
// phase, or shorten a timeout, and the test beside it asserts exactly that.
// reasonInstallerUnavailable is the InstallerResponding reason for a fact
// about this process (progress could not be read, or beacon history was
// lost), never about the machine.
const reasonInstallerUnavailable = "Unavailable"

// clusterModeJoin is the HearthInstall cluster mode that joins an existing
// cluster instead of creating one.
const clusterModeJoin = "join"

func installerRespondingCondition(st provision.BeaconState, known, everKnown bool, err error, now time.Time) metav1.Condition {
	cond := metav1.Condition{Type: "InstallerResponding"}
	switch {
	case err != nil:
		// Hearthrack could not ask. Never conflated with "the machine is silent":
		// one is a fact about the machine, the other about this process.
		cond.Status = metav1.ConditionUnknown
		cond.Reason = reasonInstallerUnavailable
		cond.Message = fmt.Sprintf("could not read installer progress: %v", err)
	case !known && everKnown:
		// This installation was known before and is not now: provisiond
		// lost its beacon history (a restart -- it stays replicas: 1, but a
		// restart still empties the in-memory store), not the machine
		// going silent. Reported the same way as "could not be asked" --
		// Unknown/Unavailable -- because it is the same kind of fact, about
		// this process rather than the machine, and design §7 already
		// reserves that reason for exactly this case.
		cond.Status = metav1.ConditionUnknown
		cond.Reason = reasonInstallerUnavailable
		cond.Message = "beacon history was lost (hearthrack-provisiond likely restarted); this says nothing about whether the installer is still running"
	case !known:
		cond.Status = metav1.ConditionFalse
		cond.Reason = "NeverSeen"
		cond.Message = "nothing has been heard from the installer: it may not have booted the media, or the network may never have come up"
	case st.LastCheckpoint == provision.CheckpointFailed:
		// subiquity ran error-commands. Checked before any freshness case:
		// the heartbeat started at early keeps arriving until the installer
		// environment dies, and must not make a failed install read as a
		// running one. What failed is on the machine's console, not here.
		//
		// Dated by FailedAt, not LastSeen: that same heartbeat keeps
		// LastSeen a few seconds old however long ago the failure was. A
		// zero FailedAt is a provisiond that predates the field, and gets
		// no age rather than a wrong one.
		cond.Status = metav1.ConditionFalse
		cond.Reason = "InstallerFailed"
		if st.FailedAt.IsZero() {
			cond.Message = "the installer reported that the install failed; the cause is on the machine's console"
		} else {
			cond.Message = fmt.Sprintf("the installer reported that the install failed at %s, %s ago; the cause is on the machine's console",
				st.FailedAt.UTC().Format(time.RFC3339), now.Sub(st.FailedAt).Round(time.Second))
		}
	case now.Sub(st.LastSeen) > beaconLostAfter && st.LastCheckpoint == provision.CheckpointLate:
		// late is the last thing the installer sends before subiquity
		// reboots the machine, so the heartbeat stops within seconds of it
		// on every successful install -- and WaitForOurSystem then waits
		// out a full POST and boot, minutes past beaconLostAfter. Status
		// stays False: the installer genuinely is not responding. But the
		// reason and message must not read as a fault, or every successful
		// install spends its last minutes under a condition that tells an
		// operator to go debug partitioning. A distinct reason, not just a
		// distinct message, so an operator can filter on it.
		cond.Status = metav1.ConditionFalse
		cond.Reason = "Rebooting"
		cond.Message = fmt.Sprintf("base system installed %s ago; the machine is rebooting into it",
			now.Sub(st.LastSeen).Round(time.Second))
	case now.Sub(st.LastSeen) > beaconLostAfter:
		cond.Status = metav1.ConditionFalse
		cond.Reason = "HeartbeatLost"
		cond.Message = fmt.Sprintf("last reached %s, %s ago, and has not reported since",
			st.LastCheckpoint, now.Sub(st.LastSeen).Round(time.Second))
	default:
		cond.Status = metav1.ConditionTrue
		cond.Reason = "Heartbeat"
		cond.Message = fmt.Sprintf("at %s, last reported %s ago; an installer that stays here is waiting on a question",
			st.LastCheckpoint, now.Sub(st.LastSeen).Round(time.Second))
	}
	return cond
}

// HearthInstallReconciler turns a HearthInstall into a running installation.
//
// It is thin on purpose: every judgment about what an installation does --
// phase order, cleanup, retry-or-not -- lives in internal/provision, which
// Task 10's hearthrack bootstrap command reaches the same way. This reconciler's
// own job is narrower: translate the CRD into a provision.Spec, refuse the
// three things a CEL rule cannot check because CEL sees only the object
// being validated and never another one (a missing HearthMachine, an
// unknown disk, a hostname collision), supply the four interfaces
// provision.Deps declares, and write what provision.Install reports back to
// status.
type HearthInstallReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder

	// NewBMC builds the BMC a HearthMachine's Redfish credentials describe.
	// Tests replace it; production wiring is BuildRedfishBMC below, which
	// mirrors BuildRedfishClient's Secret/TLS resolution (redfish_client.go)
	// rather than inventing a second way to read a BMC credential.
	NewBMC func(ctx context.Context, kube client.Client, namespace string, bmc hearthrackv1beta1.BMCSpec) (provision.BMC, error)

	Images provision.ImageStore
	SSH    provision.SSHClient
	Nodes  provision.NodeChecker

	// Progress reads what an installation has reported to provisiond. It is
	// diagnosis only: nothing read through it may end, advance or fail a
	// phase. Left nil, the InstallerResponding condition is simply never
	// written and every install behaves exactly as it did before this
	// existed.
	Progress provision.ProgressReader

	// ProvisiondMediaURL is the address a machine's BMC reaches
	// hearthrack-provisiond's media listener at. It is the same value Images was
	// configured with; it is carried separately because Images is an
	// interface and cannot be asked.
	//
	// Unset or malformed, this reconciler refuses in Pending, before
	// anything is built or the machine is touched. It is deliberately NOT a
	// manager start-up gate: it was one, which made a flag only this
	// controller uses block a cluster that will never provision a machine
	// from upgrading at all.
	ProvisiondMediaURL string

	// OperatorNamespace is where a cluster-init install's kubeconfig Secret
	// is written -- the operator's own namespace, not the HearthInstall's,
	// because the Secret's OwnerReference only means anything to the
	// garbage collector when it resolves within the same namespace as the
	// child object; a HearthInstall this manager watches cluster-wide could
	// otherwise leave the Secret in a namespace the operator itself never
	// touches again. Left empty, writeKubeconfigSecret falls back to the
	// HearthInstall's own namespace -- the only sound choice when no operator
	// namespace was configured, and what every test in this package uses.
	OperatorNamespace string

	// PhaseTimeout and Poll configure every provision.Install call this
	// reconciler makes. Left nil/zero, defaultPhaseTimeouts/defaultPoll
	// apply; tests that need to prove a timeout set these to a fraction of a
	// second instead of waiting out the production budget.
	PhaseTimeout map[provision.Phase]time.Duration
	Poll         time.Duration

	// mu guards inFlight: which machineRef currently has a provision.Install
	// call running in a goroutine this process started, and which
	// HearthInstall UID owns it.
	//
	// Keyed by machineRef, not by the HearthInstall's own UID: a BMC is what
	// Reset/InsertMedia/EjectMedia actually act on, and two different
	// HearthInstall objects naming the same machineRef would each carry a
	// distinct UID, so a UID-keyed map lets both pass every guard and both
	// call Reset on the same BMC at once -- one's cleanup then ejecting
	// media the other's install still needs attached.
	//
	// It is memory, not a durable lock: a manager restart loses it, which is
	// exactly the case Reconcile's own restart-recovery branch and the
	// finalizer's media-eject both exist to still handle correctly -- see
	// the comment on the ObservedGeneration check in Reconcile.
	mu       sync.Mutex
	inFlight map[string]types.UID

	// tokens is the image token of each in-flight install, by object UID.
	// provision.Install produces it (Deps.ReportToken) and it is absent from
	// Result, so this is the only way to know it while the install is still
	// running -- which is exactly when it is needed.
	//
	// Deliberately NOT written to status: the token is the unguessable
	// handle protecting both the beacon route and the autoinstall seed (which carries
	// the install UID) on an unauthenticated LAN listener. Putting it on an
	// object widens who can read it to everyone with get on hearthinstalls.
	//
	// A manager restart losing this map is NOT the reachable no-token case
	// -- a restarted object's own next Reconcile finds running() false and
	// goes to failRestarted before reportInstallerLiveness is ever called,
	// so that object never asks tokenFor at all. What actually reaches an
	// empty lookup is two different HearthInstall objects naming the same
	// machineRef in their Spec: see reportInstallerLiveness's own comment
	// on its no-token branch for why, and why the condition it writes
	// there says so by name rather than reporting a silent machine.
	tokens map[types.UID]string

	// seenBeacon remembers, by object UID, that provisiond has answered
	// known == true for this installation at least once. Guarded by mu
	// alongside inFlight and tokens.
	//
	// It exists so a later known == false is not misread. Progress alone
	// cannot tell "the machine has never spoken" from "provisiond restarted
	// and lost its in-memory store" -- both are a 404 today. Once this
	// installation has been seen, a later false is the second case:
	// provisiond's memory, not the machine's silence.
	//
	// Once set, never cleared for the life of this installation --
	// deliberately: a beacon that arrived and then stopped is still a fact
	// that happened, and provisiond losing its own memory of it must not
	// make this reconciler forget too. Dropped in finishInstall alongside
	// the token, so it cannot leak past the installation it describes.
	seenBeacon map[types.UID]bool
}

// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthinstalls,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthinstalls/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthinstalls/finalizers,verbs=update
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthmachines,verbs=get;list;watch
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthtasks,verbs=create
// +kubebuilder:rbac:groups=hearthrack.com,resources=hearthtasks/status,verbs=get;update;patch
// SSH key, join token and BMC credentials: get in the HearthInstall's
// namespace (hearthrack-manager-secret-reader, bound per namespace). The
// kubeconfig Secret is created in the manager's own namespace (the Role
// below) when POD_NAMESPACE is set, else in the HearthInstall's namespace,
// which then needs hearthrack-manager-secret-writer.
// +kubebuilder:rbac:groups="",namespace=hearthrack-system,resources=secrets,verbs=get;create
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch

// Reconcile drives one HearthInstall.
func (r *HearthInstallReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var fi hearthrackv1beta1.HearthInstall
	if err := r.Get(ctx, req.NamespacedName, &fi); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !fi.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, &fi)
	}

	if !controllerutil.ContainsFinalizer(&fi, hearthInstallFinalizer) {
		controllerutil.AddFinalizer(&fi, hearthInstallFinalizer)
		return ctrl.Result{}, r.Update(ctx, &fi)
	}

	// An installation runs once. Without this, every resync replays a
	// destructive operation -- the resync interval would become the
	// reinstall interval.
	if fi.Status.Phase == string(provision.PhaseReady) || fi.Status.Phase == string(provision.PhaseFailed) {
		return ctrl.Result{}, nil
	}

	// The machine this object targets is currently being driven by a
	// goroutine this same process started -- either for this exact object
	// (the ordinary "still running" case) or, because inFlight is keyed by
	// machineRef and not by UID, for a *different* HearthInstall naming the
	// same machine. Either way, nothing more may start against this
	// machineRef right now.
	if r.running(fi.Spec.MachineRef) {
		r.reportInstallerLiveness(ctx, &fi)
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}

	// committed reports whether *this* generation of *this* object was
	// already handed to provision.Install by some earlier Reconcile call --
	// stamped synchronously into status.observedGeneration, further down,
	// in the same call that starts the goroutine, strictly before that
	// goroutine is spawned. Checked only after running() above, and not
	// before: r.running is keyed by machineRef, so a label edit that bumps
	// Generation while a genuinely-running install is still in flight in
	// *this* process must not fall through past the running() guard just
	// because ObservedGeneration (stamped at the older generation) no
	// longer matches.
	//
	// If committed and running() is false, the goroutine that was driving
	// it is simply gone: either this manager restarted mid-install (inFlight
	// is memory, lost on restart) or, in the same shape, the process was
	// killed. A resync interval replaying that would make the restart
	// interval the reinstall interval, and the machine's real state is
	// unknown at that point -- media may still be attached, a boot override
	// may still be set, disks may be mid-write. finalize's own comment
	// already reads this identical combination -- non-terminal phase, plus
	// running() == false -- as "there is cleanup to do here"; Reconcile must
	// not read it as "start an install" instead.
	if fi.Status.ObservedGeneration == fi.Generation {
		return r.failRestarted(ctx, &fi)
	}

	fm, err := r.getMachine(ctx, fi.Namespace, fi.Spec.MachineRef)
	if err != nil {
		return r.failPending(ctx, &fi, fmt.Sprintf("machine %q: %v", fi.Spec.MachineRef, err))
	}

	// Before the BMC is touched and before anything is built: an image
	// whose boot arguments point nowhere a BMC can reach is an install that
	// wipes nothing and hangs until its phase deadline, with nothing in the
	// object saying the operator's cluster was never configured for this.
	//
	// The media Service ships closed (ClusterIP), and the shipped manifests
	// carry a placeholder URL, so an install on a cluster nobody opened for
	// provisioning lands here -- which is why the message says what to open
	// and not only what is wrong. This cannot tell whether a well-formed
	// URL actually reaches the Service: an operator may front it with a
	// load balancer of their own, so a real but unreachable address still
	// surfaces later, as the MediaAttached deadline.
	if err := provision.ValidateMediaURL(r.ProvisiondMediaURL); err != nil {
		return r.failPending(ctx, &fi, fmt.Sprintf(
			"hearthrack-provisiond's media URL (the manager's -provisiond-media-url flag, the chart's provisiond.media.url) %v -- this cluster is not configured to provision machines: expose the hearthrack-provisiond-media Service (ClusterIP, closed, by default) to the BMCs' network and set this URL to the address they reach it at", err))
	}

	if err := r.checkNotALiveClusterMember(ctx, fi.Spec.Hostname, fi.Spec.Network.Address); err != nil {
		return r.failPending(ctx, &fi, err.Error())
	}
	if err := r.checkHostnameNotTaken(ctx, &fi); err != nil {
		return r.failPending(ctx, &fi, err.Error())
	}

	bmc, err := r.NewBMC(ctx, r.Client, fi.Namespace, fm.Spec.BMC)
	if err != nil {
		return r.failPending(ctx, &fi, fmt.Sprintf("building a BMC client for machine %s: %v", fm.Name, err))
	}

	sshPub, sshPriv, err := r.readSSHKey(ctx, fi.Namespace, fi.Spec.SSHKeyRef)
	if err != nil {
		return r.failPending(ctx, &fi, fmt.Sprintf("reading SSH key %s: %v", fi.Spec.SSHKeyRef, err))
	}

	var joinToken string
	if fi.Spec.Cluster.Mode == clusterModeJoin {
		joinToken, err = r.readJoinToken(ctx, fi.Namespace, fi.Spec.Cluster.JoinTokenRef)
		if err != nil {
			return r.failPending(ctx, &fi, fmt.Sprintf("reading join token %s: %v", fi.Spec.Cluster.JoinTokenRef, err))
		}
	}

	if !r.startInstall(fi.Spec.MachineRef, fi.UID) {
		// A concurrent reconcile already won the race to start this
		// machineRef -- for this object or another one naming it.
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}

	// Stamped synchronously, before the goroutine below is spawned, and
	// blocking: a process that dies between this Patch succeeding and the
	// goroutine's own first status write leaves status.observedGeneration
	// committed for this generation with no goroutine behind it in any
	// future process -- which is exactly the signal this Reconcile's own
	// restart-recovery check above reads as "resume is unsafe, fail
	// closed". Committing this *after* startInstall's in-memory claim,
	// rather than before, would leave a window where a crash between the
	// two could lose the in-memory claim (restart) while this write never
	// happened -- undetectable as a restart at all. Ordered the other way,
	// a crash in that same window is still caught: the durable write
	// happened, inFlight did not survive, and the check above reads that
	// correctly as "unsafe to resume".
	patch := client.MergeFrom(fi.DeepCopy())
	fi.Status.ObservedGeneration = fi.Generation
	if err := r.Status().Patch(ctx, &fi, patch); err != nil {
		r.finishInstall(fi.Spec.MachineRef, fi.UID)
		return ctrl.Result{}, err
	}

	// The install UID is generated here, per run. It used to be
	// string(fi.UID) -- the object's own metadata.uid, which every
	// viewer-tier account can read with `kubectl get hearthinstall -o yaml`
	// BEFORE the install runs, which is when knowing it would matter.
	//
	// It is not written to any readable field on the happy path. It is not
	// secret afterwards either, and saying otherwise would be the same kind
	// of overclaim this replaced: on a marker mismatch,
	// provision.WaitForOurSystem's error names both the UID found and the
	// UID expected, and finishStatus writes that error into
	// status.message. So a FAILED install publishes its own UID. That costs
	// nothing -- a UID is scoped to one installation and is dead the moment
	// that installation ends, which is exactly when this happens.
	//
	// What the marker is for (design §7) is making trust-on-first-use
	// proportionate: an impostor answering at the target address would have
	// to present a UID that existed nowhere but inside this installation.
	// A value anyone with read access can look up does not carry that, and
	// three places in this codebase stated that it did.
	//
	// 16 bytes from crypto/rand, hex-encoded -- the same shape
	// cmd/bootstrap's newInstallUID and provision's newToken use, for the
	// same reason. It lives in this goroutine's Spec and nowhere else; a
	// manager restart loses it, which is correct, because a restart
	// mid-install is a failed install either way (failRestarted above).
	installUID, err := newInstallUID()
	if err != nil {
		r.finishInstall(fi.Spec.MachineRef, fi.UID)
		return r.failPending(ctx, &fi, fmt.Sprintf("generating an install UID: %v", err))
	}

	spec := toProvisionSpec(&fi, installUID, sshPub, joinToken)
	opts := r.options(&fi, sshPriv)
	key := client.ObjectKeyFromObject(&fi)
	// Captured as a scalar rather than read through &fi inside the closure
	// below: that closure runs on the goroutine spawned a few lines down,
	// after Reconcile has returned and &fi has been handed to recordTask in
	// between -- reading fi.UID from inside the closure would be reading an
	// object someone else has had a pointer to.
	uid := fi.UID
	deps := provision.Deps{
		BMC:         bmc,
		Images:      r.Images,
		SSH:         r.SSH,
		Nodes:       r.Nodes,
		Report:      func(p provision.Phase) { r.reportPhase(context.WithoutCancel(ctx), key, p) },
		ReportToken: func(tok string) { r.rememberToken(uid, tok) },
	}

	r.recordTask(ctx, &fi, hearthrackv1beta1.TaskVerbCreate,
		fmt.Sprintf("install %s on machine %s", fi.Spec.Hostname, fi.Spec.MachineRef))

	go r.runInstall(ctx, fi.Spec.MachineRef, uid, key, deps, spec, opts)

	log.Info("started HearthInstall", "hearthinstall", req.NamespacedName, "machine", fi.Spec.MachineRef)
	return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
}

// failRestarted handles a non-terminal HearthInstall whose current
// generation was already committed to provision.Install (status.
// observedGeneration == metadata.generation) but has no goroutine driving
// it in this process. A restart mid-install is a failed install, not a
// resumed one: replaying the destructive sequence because a process died is
// the same fault a resync interval replaying it would be, and the
// machine's real state -- media attached or not, boot override set or not,
// disks mid-write or not -- is unknown at this point. It is never retried
// automatically, the same as any other Install failure; a retry is a new
// HearthInstall, created deliberately.
//
// The cleanup attempted here is the same one finalize makes on deletion:
// eject media, clear the boot override. A failure to do so is folded into
// the recorded message rather than returned as an error, because unlike
// finalize -- which must not let the object be deleted while cleanup is
// unresolved -- there is nothing to block here; retrying this exact
// function on the next resync would attempt the identical cleanup against
// the identical unknown machine state, not converge on anything new.
func (r *HearthInstallReconciler) failRestarted(ctx context.Context, fi *hearthrackv1beta1.HearthInstall) (ctrl.Result, error) {
	prevPhase := fi.Status.Phase
	if prevPhase == "" {
		// Committed (observedGeneration stamped) but the goroutine died
		// before its own first report(PhasePending) call ever landed --
		// still Pending is where every install starts.
		prevPhase = string(provision.PhasePending)
	}
	msg := fmt.Sprintf(
		"the controller restarted mid-install (was in phase %s); a mid-install restart cannot be resumed safely and is not retried automatically -- the machine may still have installer media attached and a one-time boot override set",
		prevPhase)

	fm, err := r.getMachine(ctx, fi.Namespace, fi.Spec.MachineRef)
	if err == nil {
		if bmc, berr := r.NewBMC(ctx, r.Client, fi.Namespace, fm.Spec.BMC); berr == nil {
			ejectErr := bmc.EjectMedia(ctx)
			clearErr := bmc.ClearBootOverride(ctx)
			if ejectErr != nil || clearErr != nil {
				msg = fmt.Sprintf("%s (cleanup also failed: eject=%v clear=%v)", msg, ejectErr, clearErr)
			}
		}
	}

	patch := client.MergeFrom(fi.DeepCopy())
	fi.Status.Phase = string(provision.PhaseFailed)
	fi.Status.FailedPhase = prevPhase
	fi.Status.Message = truncateString(msg, 512)
	now := metav1.Now()
	fi.Status.PhaseSince = &now
	// An InstallerResponding condition from before the restart would
	// otherwise survive on this now-terminal object: inFlight/tokens are
	// lost on restart, but status.conditions is durable, and this is the
	// one exit that reaches Failed without going through finishStatus's own
	// removal of it.
	meta.RemoveStatusCondition(&fi.Status.Conditions, "InstallerResponding")
	if err := r.Status().Patch(ctx, fi, patch); err != nil {
		return ctrl.Result{}, err
	}
	r.Recorder.Event(fi, corev1.EventTypeWarning, "InstallRestarted", msg)
	r.recordTask(ctx, fi, hearthrackv1beta1.TaskVerbUpdate,
		fmt.Sprintf("install %s on machine %s reached Failed: controller restarted mid-install", fi.Spec.Hostname, fi.Spec.MachineRef))
	return ctrl.Result{}, nil
}

// runInstall is the goroutine Reconcile starts, keyed by machineRef so
// running() and startInstall() below can tell "already in flight" apart
// from "not yet started" without touching the apiserver. It always frees
// its slot on return, success or failure -- inFlight tracks "a call is
// running", not "the last call succeeded".
//
// ctx is the manager's own long-lived context (passed through from
// Reconcile, which controller-runtime hands the manager's Start context
// unwrapped -- there is no per-Reconcile-call cancellation to accidentally
// inherit here), not context.Background(): on shutdown the manager cancels
// it, which unwinds provision.Install's in-progress phase the same way any
// other deadline does, and its cleanup defer -- built on
// context.WithoutCancel internally -- still gets its own budget to eject
// media and clear the boot override before the process exits. The two
// status-writing calls below use a value derived with context.WithoutCancel
// for the same reason install.go's own cleanup does: the record of what
// happened must still be written even if ctx is already Done.
func (r *HearthInstallReconciler) runInstall(ctx context.Context, machineRef string, uid types.UID, key client.ObjectKey, deps provision.Deps, spec provision.Spec, opts provision.Options) {
	defer r.finishInstall(machineRef, uid)
	res, err := provision.Install(ctx, deps, spec, opts)
	r.finishStatus(context.WithoutCancel(ctx), key, machineRef, res, err)
}

// running reports whether a provision.Install call for machineRef is active
// in this process -- for this HearthInstall or, since a BMC is what is
// actually being driven and two objects can name the same machineRef, for a
// different one. Read-only and unlocked-fast-path-free on purpose: it is
// called on every reconcile of an object that has not reached a terminal
// phase yet, so it has to be cheap, but it must never race startInstall's
// check-and-set below -- both take the same mutex.
func (r *HearthInstallReconciler) running(machineRef string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.inFlight[machineRef]
	return ok
}

// startInstall atomically claims machineRef for uid, returning false if it
// was already claimed -- by this object or another one naming the same
// machine. This is the actual run-once guard against a race two concurrent
// Reconcile calls could otherwise hit: running() above is a fast, separate
// read that lets Reconcile skip the rest of its own work early, but only
// startInstall's check-and-set is what may not run twice for the same
// machineRef.
func (r *HearthInstallReconciler) startInstall(machineRef string, uid types.UID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inFlight == nil {
		r.inFlight = map[string]types.UID{}
	}
	if _, ok := r.inFlight[machineRef]; ok {
		return false
	}
	r.inFlight[machineRef] = uid
	return true
}

func (r *HearthInstallReconciler) finishInstall(machineRef string, uid types.UID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inFlight, machineRef)
	delete(r.tokens, uid)
	delete(r.seenBeacon, uid)
}

// rememberToken records the image token of an in-flight install, keyed by
// the HearthInstall's UID. It is provision.Deps.ReportToken's callback,
// invoked once an image exists -- see the comment on Deps.ReportToken for
// why this is the only place that token is ever kept.
func (r *HearthInstallReconciler) rememberToken(uid types.UID, token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tokens == nil {
		r.tokens = map[types.UID]string{}
	}
	r.tokens[uid] = token
}

// tokenFor returns the image token remembered for uid, if any. Absent means
// either no image has been built yet, or this manager did not start this
// installation (a restart loses tokens along with inFlight).
func (r *HearthInstallReconciler) tokenFor(uid types.UID) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tok, ok := r.tokens[uid]
	return tok, ok
}

// markSeenBeacon records that provisiond has answered known == true for uid
// at least once. See seenBeacon's own doc comment for why this is never
// unset for the life of the installation.
func (r *HearthInstallReconciler) markSeenBeacon(uid types.UID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seenBeacon == nil {
		r.seenBeacon = map[types.UID]bool{}
	}
	r.seenBeacon[uid] = true
}

// everSeenBeacon reports whether markSeenBeacon has ever been called for
// uid.
func (r *HearthInstallReconciler) everSeenBeacon(uid types.UID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seenBeacon[uid]
}

// reportInstallerLiveness refreshes the InstallerResponding condition on the
// requeue this reconciler already performs every 15 seconds while an install
// is in flight. It returns nothing: there is no outcome here a caller could
// act on, which is the point.
//
// Only during Installing. In every other phase Hearthrack has a better signal than
// a beacon -- it is talking to the BMC, or to the machine itself -- and a
// liveness condition there would be noise competing with fact.
func (r *HearthInstallReconciler) reportInstallerLiveness(ctx context.Context, fi *hearthrackv1beta1.HearthInstall) {
	if r.Progress == nil || fi.Status.Phase != string(provision.PhaseInstalling) {
		return
	}
	token, ok := r.tokenFor(fi.UID)
	if !ok {
		// Reachable, but not by a restart of *this* object: a restart loses
		// both inFlight and tokens together, and a restarted object's own
		// next Reconcile finds running() false and goes to failRestarted
		// before this method is ever called.
		//
		// What actually reaches this line: inFlight is keyed by machineRef,
		// tokens by UID. startInstall's own check-and-set does refuse two
		// goroutines from concurrently claiming the same machineRef -- but
		// nothing stops two different HearthInstall objects from naming the
		// same machineRef in their Spec in the first place (see inFlight's
		// own doc comment). When that happens, whichever object wins
		// inFlight[machineRef] is not necessarily the one tokens holds a
		// token for: a second object, still sitting at Installing from an
		// earlier run, sees r.running(machineRef) turn true because of the
		// winner, takes this branch, and finds tokenFor(fi.UID) empty
		// because the token in memory belongs to the winner's UID, not its
		// own. Said plainly rather than reported as a silent machine.
		r.setCondition(ctx, fi, installerRespondingCondition(provision.BeaconState{}, false, r.everSeenBeacon(fi.UID),
			fmt.Errorf("this manager holds no image token for this installation -- another HearthInstall now owns machine %q", fi.Spec.MachineRef), time.Now()))
		return
	}
	// Bounded independently of ctx, which is controller-runtime's reconcile
	// context and carries no deadline of its own. Progress is the one call
	// on this ImageStore that runs synchronously on the reconcile path
	// itself (Build/Remove run on the per-install goroutine instead), and
	// this reconciler processes one request at a time
	// (SetupWithManager sets no MaxConcurrentReconciles override). A
	// provisiond that accepts the connection and never answers would
	// otherwise wedge every HearthInstall reconcile indefinitely, including
	// the finalizer's media-eject -- the diagnostic this method exists to
	// report would itself become the outage. Do not remove this: a timeout
	// surfaces as InstallerResponding=Unavailable, which is already handled.
	pollCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, known, err := r.Progress.Progress(pollCtx, token)
	// Recorded before the condition is computed, so this same call's own
	// known == true (if any) already counts for "has this ever been seen".
	// Only on a successful read: an err != nil poll says nothing about
	// whether the installation is known, so it must not be allowed to
	// stand in for either known or !known here.
	if err == nil && known {
		r.markSeenBeacon(fi.UID)
	}
	r.setCondition(ctx, fi, installerRespondingCondition(st, known, r.everSeenBeacon(fi.UID), err, time.Now()))
}

// setCondition writes one condition, in the Get-then-Patch shape reportPhase
// uses. A failure to write is dropped on purpose: this is a diagnostic, and
// failing a reconcile because a diagnostic could not be recorded would let it
// affect the installation it only exists to describe.
//
// Re-checks Phase == Installing against the freshly-Get object, not the
// caller's possibly-stale fi: without this, a condition written just before
// Installing ends (the ordinary case -- WaitForOurSystem regularly outlasts
// beaconLostAfter after the installer's own reboot, so the last beacon-based
// write before Ready is usually Rebooting) is never corrected, and every
// successfully installed machine keeps a permanent condition describing a
// phase that has already ended. finishStatus removes the condition outright
// once Install returns, for the same reason: this reconciler must never be
// the last writer of a condition describing a phase that has already ended.
func (r *HearthInstallReconciler) setCondition(ctx context.Context, fi *hearthrackv1beta1.HearthInstall, cond metav1.Condition) {
	var latest hearthrackv1beta1.HearthInstall
	if err := r.Get(ctx, client.ObjectKeyFromObject(fi), &latest); err != nil {
		return
	}
	if latest.Status.Phase != string(provision.PhaseInstalling) {
		return
	}
	patch := client.MergeFrom(latest.DeepCopy())
	cond.ObservedGeneration = latest.Generation
	meta.SetStatusCondition(&latest.Status.Conditions, cond)
	if err := client.IgnoreNotFound(r.Status().Patch(ctx, &latest, patch)); err != nil {
		// Best effort by design (the next beacon rewrites it), but not silent:
		// a status that never updates looks like an installer that never moves.
		logf.FromContext(ctx).Error(err, "Could not write HearthInstall condition",
			"hearthinstall", client.ObjectKeyFromObject(fi), "condition", cond.Type)
	}
}

// reportPhase is provision.Deps.Report: called on entering every phase,
// including PhaseFailed more than once in the same call to Install (once
// for a failing phase, once for a failing cleanup in its deferred func).
// It only ever writes the latest phase it was handed -- never counts calls,
// never fires a side effect per call -- which is what keeps it correct
// under that double-Failed shape: a consumer reading the last value stays
// right no matter how many times this runs, where one treating each call as
// a discrete event would not. The one-shot side effects that do fire on
// completion (the terminal HearthTask, HostKey/NodeName/KubeconfigSecret)
// live in finishStatus instead, gated on provision.Install's actual return
// value once, not on anything this closure sees.
func (r *HearthInstallReconciler) reportPhase(ctx context.Context, key client.ObjectKey, p provision.Phase) {
	var fi hearthrackv1beta1.HearthInstall
	if err := r.Get(ctx, key, &fi); err != nil {
		return
	}
	patch := client.MergeFrom(fi.DeepCopy())
	fi.Status.Phase = string(p)
	now := metav1.Now()
	fi.Status.PhaseSince = &now
	if err := client.IgnoreNotFound(r.Status().Patch(ctx, &fi, patch)); err != nil {
		logf.FromContext(ctx).Error(err, "Could not record HearthInstall phase",
			"hearthinstall", key, "phase", string(p))
	}
}

// finishStatus runs exactly once per provision.Install call, after it has
// returned -- the single point this reconciler treats as "the installation
// is over" and the only place it writes FailedPhase, Message, HostKey,
// NodeName, KubeconfigSecret or the terminal HearthTask. res.Phase is
// Install's own final word on how this ended; reportPhase above may have
// already written the same phase moments earlier as the last of possibly
// several PhaseFailed reports, and this write is idempotent with that, not
// a second, different event.
func (r *HearthInstallReconciler) finishStatus(ctx context.Context, key client.ObjectKey, machineRef string, res provision.Result, installErr error) {
	log := logf.FromContext(ctx)

	var fi hearthrackv1beta1.HearthInstall
	if err := r.Get(ctx, key, &fi); err != nil {
		log.Error(err, "HearthInstall vanished before its result could be recorded", "hearthinstall", key)
		return
	}
	patch := client.MergeFrom(fi.DeepCopy())
	fi.Status.Phase = string(res.Phase)
	now := metav1.Now()
	fi.Status.PhaseSince = &now
	fi.Status.FailedPhase = string(res.FailedPhase)
	if installErr != nil {
		fi.Status.Message = truncateError(installErr, 512)
	} else {
		fi.Status.Message = ""
	}
	fi.Status.HostKey = res.HostKey
	fi.Status.NodeName = res.NodeName

	// This call is the one point that knows Installing has just ended, one
	// way or another -- res.Phase is never Installing itself. A condition
	// that stops describing anything is worse than none: WaitForOurSystem
	// routinely outlasts beaconLostAfter after the installer's own reboot,
	// so without this, the LAST InstallerResponding write before a normal,
	// successful Ready would almost always be Rebooting, and it would never
	// be corrected -- every successfully installed machine keeping a
	// permanent condition describing a phase that has already ended. A
	// no-op if reportInstallerLiveness never got here (installs that fail
	// before Installing never had this condition to begin with).
	meta.RemoveStatusCondition(&fi.Status.Conditions, "InstallerResponding")

	// NOT gated on res.Phase == Ready. provision.Join returns the
	// kubeconfig in the Joining phase; two later things can still fail the
	// install -- the Ready poll timing out, and cleanup failing, which a
	// Task 5 ruling deliberately made an install failure. In both cases
	// res.Kubeconfig is populated and, gated on Ready, was thrown away: the
	// cluster exists, has a node in it, and nobody can ever talk to it,
	// because the only copy of its admin credential lived in a goroutine
	// that has now returned. A failed install whose kubeconfig is saved can
	// be recovered by hand; one whose kubeconfig is gone cannot be
	// recovered at all.
	//
	// Mode == "init" is still the "did this install start a new cluster"
	// test, for the reason it always was. len() is the "is there one to
	// save" test, which under the new gating is a real question rather than
	// a restatement of Mode.
	if fi.Spec.Cluster.Mode == "init" && len(res.Kubeconfig) > 0 {
		ns := r.OperatorNamespace
		if ns == "" {
			ns = fi.Namespace
		}
		if err := r.writeKubeconfigSecret(ctx, ns, &fi, res.Kubeconfig); err != nil {
			// A cluster exists and nobody can talk to it. The kubeconfig
			// existed only in this goroutine's memory, gone the moment this
			// call returns, and this reconciler's RBAC grants secrets
			// create but not update, so there is nothing to retry with.
			// Whatever phase Install reported, that is a failure, and one
			// that cannot be recovered from -- so it must not be left
			// looking like Ready in the print column an operator scans.
			log.Error(err, "the cluster was created but its kubeconfig Secret could not be written", "hearthinstall", key)
			fi.Status.Phase = string(provision.PhaseFailed)
			// An install that already failed keeps the phase it failed in;
			// only a run that got all the way through is newly failed here.
			if fi.Status.FailedPhase == "" {
				fi.Status.FailedPhase = string(provision.PhaseReady)
			}
			msg := fmt.Sprintf("the cluster was created but saving kubeconfig Secret %s/%s-kubeconfig failed, so nobody can talk to it: %v", ns, fi.Name, err)
			if fi.Status.Message != "" {
				msg = fi.Status.Message + "; additionally, " + msg
			}
			fi.Status.Message = truncateString(msg, 512)
		} else {
			fi.Status.KubeconfigSecret = fi.Name + "-kubeconfig"
		}
	}

	if err := r.Status().Patch(ctx, &fi, patch); err != nil {
		log.Error(err, "could not record install result", "hearthinstall", key)
		return
	}

	if fi.Status.Phase == string(provision.PhaseReady) {
		r.Recorder.Event(&fi, corev1.EventTypeNormal, "InstallReady", "installation reached Ready")
	} else {
		r.Recorder.Event(&fi, corev1.EventTypeWarning, "InstallFailed", fi.Status.Message)
	}

	r.recordTask(ctx, &fi, hearthrackv1beta1.TaskVerbUpdate,
		fmt.Sprintf("install %s on machine %s reached %s", fi.Spec.Hostname, machineRef, fi.Status.Phase))
}

// failPending writes a refusal from one of the guards below -- every one of
// them fires before provision.Install is ever called, so every one of them
// fails in Pending, the phase the destructive guard lives in (design §8).
func (r *HearthInstallReconciler) failPending(ctx context.Context, fi *hearthrackv1beta1.HearthInstall, msg string) (ctrl.Result, error) {
	patch := client.MergeFrom(fi.DeepCopy())
	fi.Status.Phase = string(provision.PhaseFailed)
	fi.Status.FailedPhase = string(provision.PhasePending)
	fi.Status.Message = truncateString(msg, 512)
	now := metav1.Now()
	fi.Status.PhaseSince = &now
	if err := r.Status().Patch(ctx, fi, patch); err != nil {
		return ctrl.Result{}, err
	}
	r.Recorder.Event(fi, corev1.EventTypeWarning, "InstallRefused", msg)
	// msg first, the fixed "install X on machine Y" context after: msg is
	// the only variable-length part of this string and the one worth
	// keeping if truncateString's 200-rune cap (HearthTaskSpec.Action's CRD
	// maxLength) has to cut something. A long hostname or machineRef cutting
	// into the actual reason, rather than the reverse, is how a truncated
	// audit entry stops saying anything useful.
	r.recordTask(ctx, fi, hearthrackv1beta1.TaskVerbUpdate,
		fmt.Sprintf("refused: %s (install %s on machine %s)", msg, fi.Spec.Hostname, fi.Spec.MachineRef))
	return ctrl.Result{}, nil
}

// recordTask appends one HearthTask audit entry. This reconciler writes it
// directly with r.Client rather than through internal/uiproxy's
// TaskRecorder: that recorder brackets one HTTP request the UI made, and
// creating a HearthInstall here is a controller-driven fact with no request
// to bracket. boundAction (uiproxy) is unexported and not reachable from
// this package; truncateString (hearthmachine_controller.go) already counts
// runes rather than bytes, which is what HearthTaskSpec.Action's CRD
// maxLength counts too.
//
// A missing record must not cost the installation anything -- the same
// reasoning TaskRecorder.Start already applies -- so failures here only log.
func (r *HearthInstallReconciler) recordTask(ctx context.Context, fi *hearthrackv1beta1.HearthInstall, verb, action string) {
	log := logf.FromContext(ctx)
	task := &hearthrackv1beta1.HearthTask{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "hearthinstall-task-", Namespace: fi.Namespace},
		Spec: hearthrackv1beta1.HearthTaskSpec{
			User: hearthInstallControllerUser,
			Verb: verb,
			Target: hearthrackv1beta1.ObjectRef{
				Resource:  "hearthinstalls",
				Namespace: fi.Namespace,
				Name:      fi.Name,
			},
			Action: truncateString(action, 200),
		},
	}
	if err := r.Create(ctx, task); err != nil {
		log.Error(err, "could not record HearthTask", "hearthinstall", fi.Name)
		return
	}
	startedAt := metav1.Now()
	task.Status = hearthrackv1beta1.HearthTaskStatus{
		Phase:      hearthrackv1beta1.TaskPhaseSucceeded,
		StartedAt:  &startedAt,
		FinishedAt: &startedAt,
	}
	if err := r.Status().Update(ctx, task); err != nil {
		log.Error(err, "could not set HearthTask status", "task", task.Name)
	}
}

// getMachine reads the HearthMachine machineRef names. Its error is surfaced
// verbatim by the caller into the refusal message -- apierrors.IsNotFound's
// own error text already names the resource and the name, which is what
// "goes Failed with a message naming the missing machine" asks for.
func (r *HearthInstallReconciler) getMachine(ctx context.Context, namespace, name string) (*hearthrackv1beta1.HearthMachine, error) {
	var fm hearthrackv1beta1.HearthMachine
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &fm); err != nil {
		return nil, err
	}
	return &fm, nil
}

// checkNotALiveClusterMember is the destructive guard's third layer (design
// §8): a Node that is Ready right now is carrying workloads, and reinstalling
// the machine under it needs an explicit, separate act -- removing it from
// the cluster first -- not a HearthInstall alone. It checks both the hostname
// and the network address independently, because either one naming a Ready
// node is the same hazard: the object being created could share neither its
// name nor its address with the node it would actually overwrite.
func (r *HearthInstallReconciler) checkNotALiveClusterMember(ctx context.Context, hostname, cidrAddress string) error {
	var nodes corev1.NodeList
	if err := r.List(ctx, &nodes); err != nil {
		return fmt.Errorf("listing nodes: %w", err)
	}
	address := addressWithoutCIDR(cidrAddress)
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if !nodeIsReady(n) {
			continue
		}
		if n.Name == hostname {
			return fmt.Errorf("a Node named %q is Ready in this cluster; remove it from the cluster before reinstalling it", hostname)
		}
		for _, a := range n.Status.Addresses {
			if a.Address == address {
				return fmt.Errorf("a Ready Node (%q) already carries address %s; remove it from the cluster before reinstalling it", n.Name, address)
			}
		}
	}
	return nil
}

// checkHostnameNotTaken is the structural half of the hostname guard CEL
// cannot express, minus the Ready-node case checkNotALiveClusterMember
// already refuses with its own, more specific message: a Node occupying
// this hostname that is not Ready, or another HearthInstall -- in any
// namespace -- that names the same hostname and has not yet reached a
// terminal phase.
//
// Cluster-wide on purpose, not client.InNamespace(fi.Namespace): a hostname
// becomes a Node name, and Node names are cluster-global regardless of which
// namespace the HearthInstall that requested one lives in. This reconciler's
// RBAC is already a ClusterRole (hearthinstalls has no namespace restriction
// in config/rbac/role.yaml), so scoping the List here bought no additional
// safety, only a blind spot: two HearthInstalls in different namespaces
// naming the same hostname used to pass this check and collide on the Node
// name itself once both tried to install.
func (r *HearthInstallReconciler) checkHostnameNotTaken(ctx context.Context, fi *hearthrackv1beta1.HearthInstall) error {
	var node corev1.Node
	err := r.Get(ctx, types.NamespacedName{Name: fi.Spec.Hostname}, &node)
	if err == nil {
		return fmt.Errorf("a Node named %q already exists", fi.Spec.Hostname)
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("checking for a Node named %q: %w", fi.Spec.Hostname, err)
	}

	var installs hearthrackv1beta1.HearthInstallList
	if err := r.List(ctx, &installs); err != nil {
		return fmt.Errorf("listing HearthInstalls: %w", err)
	}
	for i := range installs.Items {
		other := &installs.Items[i]
		// Compared by UID, not by Name: Name alone is only unique within a
		// namespace, and this list is no longer scoped to one -- two
		// different objects in two different namespaces can share a Name,
		// and a Name-only comparison would wrongly treat one as "this
		// object itself" and skip it.
		if other.UID == fi.UID || other.Spec.Hostname != fi.Spec.Hostname {
			continue
		}
		if other.Status.Phase == string(provision.PhaseReady) || other.Status.Phase == string(provision.PhaseFailed) {
			continue
		}
		return fmt.Errorf("HearthInstall %q already targets hostname %q and has not reached a terminal phase", other.Namespace+"/"+other.Name, fi.Spec.Hostname)
	}
	return nil
}

// There is no checkDisksKnown here. It was removed: internal/redfish
// deliberately leaves Inventory.Drives nil (redfish/client.go's Probe --
// physical drives live under HPE's OEM SmartStorage tree on an iLO4, which
// nothing in this codebase walks), and hearthmachine_controller.go's
// mapInventory carries that nil straight through, so the check could never
// see a disk regardless of the machine's real inventory -- every real
// HearthInstall naming disks, which CEL requires for both defined layouts,
// would refuse in Pending unconditionally. Separately, even with a
// populated inventory, DriveInfo.Name (a Redfish drive name) and
// InstallDisk.ByID (CEL-forced to /dev/disk/by-id/...) are different
// namespaces a BMC has no way to reconcile: nothing about a Redfish drive
// name predicts what the installed kernel will call it under
// /dev/disk/by-id. The guard this task's brief specified could only ever
// pass against a fixture built to agree with itself. The disk-level check
// that actually runs where the disks are is the installer's on-machine size
// assertion (design §8, layer 4); a controller-side equivalent is on the
// lot's list of gaps to close, not a check kept here in a shape that never
// worked.

// addressWithoutCIDR strips a CIDR suffix ("192.0.2.210/24" ->
// "192.0.2.210"), so an address from HearthInstallSpec.Network -- always a
// CIDR, per its CEL rule -- can be compared against a corev1.NodeAddress,
// which never carries one.
func addressWithoutCIDR(s string) string {
	if before, _, ok := strings.Cut(s, "/"); ok {
		return before
	}
	return s
}

// readSSHKey reads the Secret SSHKeyRef names. Its shape is fixed by
// HearthInstallSpec.SSHKeyRef's own doc comment: "id" (private) and "id.pub"
// (public). Only the public half ever reaches an installer image --
// provision.RenderAutoinstall enforces that on Spec.SSHPublicKey -- so nothing
// here needs to re-check that "id.pub" doesn't also carry the private half;
// that is autoinstall.go's checkPublicKeyOnly's job, downstream in
// provision.Install.
func (r *HearthInstallReconciler) readSSHKey(ctx context.Context, namespace, name string) (pub string, priv []byte, err error) {
	var sec corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &sec); err != nil {
		return "", nil, err
	}
	pubBytes, ok := sec.Data["id.pub"]
	if !ok || len(pubBytes) == 0 {
		return "", nil, fmt.Errorf("secret %s/%s has no id.pub", namespace, name)
	}
	privBytes, ok := sec.Data["id"]
	if !ok || len(privBytes) == 0 {
		return "", nil, fmt.Errorf("secret %s/%s has no id", namespace, name)
	}
	return strings.TrimSpace(string(pubBytes)), privBytes, nil
}

// readJoinToken reads the Secret JoinTokenRef names. Its key is not fixed
// anywhere else in this lot -- hearthinstall_types.go's CEL rule requires
// joinTokenRef to be set for mode: join but is silent on the Secret's
// shape, the way BMCSpec.CredentialsRef ("username"/"password") and
// SSHKeyRef ("id"/"id.pub") both are documented to be. "token" is this
// reconciler's own choice, made here for lack of a precedent to follow.
//
// "node-token" is accepted too, and checked first: it is the literal
// filename the token lives at on a k3s server
// (/var/lib/rancher/k3s/server/node-token, the same path
// hearthinstall_types.go's own CEL error message names), so
// `kubectl create secret generic --from-file=/var/lib/rancher/k3s/server/node-token`
// -- the command an administrator actually runs, per design §6 -- produces
// a Secret keyed "node-token", not "token". Refusing that at runtime with
// no hint of the expected key is a worse first encounter with this
// reconciler than accepting the key the documented command actually
// produces.
func (r *HearthInstallReconciler) readJoinToken(ctx context.Context, namespace, name string) (string, error) {
	var sec corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &sec); err != nil {
		return "", err
	}
	for _, key := range []string{"node-token", "token"} {
		if tok := sec.Data[key]; len(tok) > 0 {
			return strings.TrimSpace(string(tok)), nil
		}
	}
	return "", fmt.Errorf("secret %s/%s has neither a node-token nor a token key", namespace, name)
}

// writeKubeconfigSecret stores a cluster-init install's kubeconfig, in
// namespace -- the operator's own namespace when one is configured
// (Reconciler.OperatorNamespace), the HearthInstall's own otherwise. design
// §6: without this, a new cluster exists and nobody can talk to it.
//
// An OwnerReference is set only when namespace equals owner's own
// namespace: Kubernetes' garbage collector resolves an OwnerReference by
// looking the owner up *within the child's namespace*, so one pointing at
// an object in a different namespace is accepted by the API server but
// never acted on -- setting it anyway would claim a cleanup guarantee this
// call cannot actually make. When they match (every test in this package,
// and any single-tenant deployment where HearthInstall and the operator
// share a namespace), it is what stops deleting the HearthInstall from
// orphaning a cluster-admin credential forever: nothing else in this
// reconciler deletes this Secret.
func (r *HearthInstallReconciler) writeKubeconfigSecret(ctx context.Context, namespace string, owner *hearthrackv1beta1.HearthInstall, kubeconfig []byte) error {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: owner.Name + "-kubeconfig", Namespace: namespace},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{"kubeconfig": kubeconfig},
	}
	if namespace == owner.Namespace {
		if err := controllerutil.SetControllerReference(owner, sec, r.Scheme); err != nil {
			return fmt.Errorf("setting owner reference: %w", err)
		}
	}
	return r.Create(ctx, sec)
}

// toProvisionSpec translates the CRD into the Kubernetes-free Spec
// provision.Install actually runs against.
// newInstallUID generates the value provision.Spec.UID carries: proof,
// checked over SSH by provision.WaitForOurSystem, that the machine
// answering at the target address is the one this exact run installed and
// not merely something already listening there. It must be unguessable by
// anything that can read the HearthInstall, which is why it is not derived
// from the object.
func newInstallUID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating install UID: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func toProvisionSpec(fi *hearthrackv1beta1.HearthInstall, installUID, sshPublicKey, joinToken string) provision.Spec {
	disks := make([]provision.Disk, 0, len(fi.Spec.Layout.Disks))
	for _, d := range fi.Spec.Layout.Disks {
		disks = append(disks, provision.Disk{ByID: d.ByID, SizeBytes: d.SizeBytes})
	}
	return provision.Spec{
		UID:      installUID,
		Hostname: fi.Spec.Hostname,
		Network: provision.Network{
			Address: fi.Spec.Network.Address,
			Gateway: fi.Spec.Network.Gateway,
			DNS:     fi.Spec.Network.DNS,
			Bond:    toProvisionBond(fi.Spec.Network.Bond),
			VLAN:    toProvisionVLAN(fi.Spec.Network.VLAN),
		},
		Layout: provision.Layout{
			Kind:  provision.LayoutKind(fi.Spec.Layout.Kind),
			Disks: disks,
		},
		SSHPublicKey: sshPublicKey,
		Cluster: provision.ClusterTarget{
			Mode:       provision.ClusterMode(fi.Spec.Cluster.Mode),
			ServerURL:  fi.Spec.Cluster.ServerURL,
			JoinToken:  joinToken,
			K3sVersion: fi.Spec.Cluster.K3sVersion,
		},
	}
}

// options builds the per-call Options provision.Install needs beyond Spec:
// the account and key it authenticates as, the budgets each phase runs
// under, and the destructive guard's hand-retyped confirmation.
func (r *HearthInstallReconciler) options(fi *hearthrackv1beta1.HearthInstall, sshKey []byte) provision.Options {
	phaseTimeout := r.PhaseTimeout
	if phaseTimeout == nil {
		phaseTimeout = defaultPhaseTimeouts
	}
	poll := r.Poll
	if poll <= 0 {
		poll = defaultPoll
	}
	return provision.Options{
		BootMode:      fi.Spec.BootMode,
		SSHUser:       provision.NodeUser,
		SSHKey:        sshKey,
		NodeAddress:   addressWithoutCIDR(fi.Spec.Network.Address),
		ConfirmSerial: fi.Spec.ConfirmSerial,
		PhaseTimeout:  phaseTimeout,
		Poll:          poll,
	}
}

// finalize runs on deletion. It ejects media and clears the boot override
// through the same BMC path a running install would have used, so a
// HearthInstall deleted mid-flight does not strand the machine with media
// attached and a one-time boot override set (design §10).
//
// A running goroutine for this machine is left to finish rather than raced:
// provision.Install already ejects media and clears the boot override on
// every one of its own exits (install.go's cleanup defer), so requeueing
// until it is done is simpler than two callers issuing BMC writes at once.
// The case this finalizer actually exists for is the one running() cannot
// see at all -- a manager restart during Preparing/MediaAttached/Installing
// loses inFlight, and the object's own status.phase (not Ready or Failed)
// combined with running() being false is exactly what tells this finalizer
// there is real cleanup to do here, not merely to wait for. Reconcile's own
// restart-recovery branch (the ObservedGeneration check) reads that
// identical combination the same way, for the same reason, on the
// non-deleting path.
func (r *HearthInstallReconciler) finalize(ctx context.Context, fi *hearthrackv1beta1.HearthInstall) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(fi, hearthInstallFinalizer) {
		return ctrl.Result{}, nil
	}
	if r.running(fi.Spec.MachineRef) {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	fm, err := r.getMachine(ctx, fi.Namespace, fi.Spec.MachineRef)
	if err == nil {
		bmc, berr := r.NewBMC(ctx, r.Client, fi.Namespace, fm.Spec.BMC)
		if berr == nil {
			ejectErr := bmc.EjectMedia(ctx)
			clearErr := bmc.ClearBootOverride(ctx)
			if ejectErr != nil || clearErr != nil {
				return ctrl.Result{}, fmt.Errorf("finalizer: ejecting media / clearing boot override for %s: eject=%v clear=%v",
					fi.Name, ejectErr, clearErr)
			}
		}
		// A BMC Hearthrack can no longer reach must not block deletion forever:
		// there is nothing left this finalizer could still eject media
		// from, and the object staying undeletable would be a worse outcome
		// than a machine an operator now has to check by hand.
	}
	// A machine that no longer exists is the same case, for the same reason.

	controllerutil.RemoveFinalizer(fi, hearthInstallFinalizer)
	return ctrl.Result{}, r.Update(ctx, fi)
}

// BuildRedfishBMC mirrors BuildRedfishClient (redfish_client.go): the same
// Secret and TLS resolution, because a second way to read a BMC credential
// is exactly what that file's existing pattern exists to prevent. It
// returns a provision.BMC rather than a redfish.Client because
// provision.RedfishBMC needs the raw baseURL/username/password/TLS config
// directly -- redfish.Client's interface has no method that would let
// provision.RedfishBMC reach into an already-built *client for them. It is
// the reconciler's NewBMC in production, the same way BuildRedfishClient is
// HearthMachineReconciler's NewClient in cmd/main.go.
func BuildRedfishBMC(ctx context.Context, kube client.Client, namespace string, bmc hearthrackv1beta1.BMCSpec) (provision.BMC, error) {
	var sec corev1.Secret
	if err := kube.Get(ctx, types.NamespacedName{Name: bmc.CredentialsRef, Namespace: namespace}, &sec); err != nil {
		return nil, err
	}
	user := string(sec.Data["username"])
	pass := string(sec.Data["password"])
	if user == "" || pass == "" {
		return nil, fmt.Errorf("secret %s/%s must carry both username and password", namespace, bmc.CredentialsRef)
	}

	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	switch {
	case bmc.TLS.InsecureSkipVerify:
		tlsCfg.InsecureSkipVerify = true
	case bmc.TLS.CABundleRef != "":
		var cm corev1.ConfigMap
		if err := kube.Get(ctx, types.NamespacedName{Name: bmc.TLS.CABundleRef, Namespace: namespace}, &cm); err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(cm.Data["ca.crt"])) {
			return nil, fmt.Errorf("configmap %s/%s has no usable ca.crt", namespace, bmc.TLS.CABundleRef)
		}
		tlsCfg.RootCAs = pool
	}

	return provision.NewRedfishBMC("https://"+bmc.Address, user, pass, tlsCfg), nil
}

// ClusterNodeChecker is the production provision.NodeChecker: Hearthrack's own
// cluster when kubeconfig is nil, per provision.NodeChecker's own documented
// contract, and a fresh client-go Clientset built from kubeconfig otherwise.
// It is built fresh on every ClusterInit call rather than cached, because
// that kubeconfig only exists once provision.Join has returned it -- long
// after this reconciler, and any NodeChecker it holds, was constructed.
type ClusterNodeChecker struct {
	// Hearthrack is Hearthrack's own cluster client, used only when kubeconfig is nil.
	Hearthrack client.Client
}

func (n *ClusterNodeChecker) NodeReady(ctx context.Context, kubeconfig []byte, name string) (bool, error) {
	if kubeconfig == nil {
		var node corev1.Node
		if err := n.Hearthrack.Get(ctx, types.NamespacedName{Name: name}, &node); err != nil {
			return false, err
		}
		return nodeIsReady(&node), nil
	}

	restCfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return false, fmt.Errorf("parsing the new cluster's kubeconfig: %w", err)
	}
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return false, fmt.Errorf("building a client for the new cluster: %w", err)
	}
	node, err := cs.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	return nodeIsReady(node), nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *HearthInstallReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hearthrackv1beta1.HearthInstall{}).
		Named("hearthinstall").
		Complete(r)
}

// toProvisionBond carries the bond to the renderer. It exists so that a
// field added to InstallBond fails to reach provision visibly, here, rather
// than vanishing the way the first vlan and bond fields did.
func toProvisionBond(b *hearthrackv1beta1.InstallBond) *provision.Bond {
	if b == nil {
		return nil
	}
	members := make([]string, 0, len(b.Members))
	for _, m := range b.Members {
		members = append(members, string(m))
	}
	return &provision.Bond{Members: members}
}

// toProvisionVLAN carries the VLAN to the renderer.
func toProvisionVLAN(v *hearthrackv1beta1.InstallVLAN) *provision.VLAN {
	if v == nil {
		return nil
	}
	return &provision.VLAN{ID: v.ID, ParentMAC: string(v.ParentMAC)}
}
