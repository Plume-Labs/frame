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
	"errors"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	"github.com/hearthrack/hearthrack/internal/agent"
	"github.com/hearthrack/hearthrack/internal/redfish"
)

// fakeRedfish and fakeTimeoutError live in hearthmachine_fake_test.go.

var _ = Describe("HearthMachine controller", func() {
	var (
		fake *fakeRedfish
		r    *HearthMachineReconciler
	)

	newSecret := func(name string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			StringData: map[string]string{"username": "admin", "password": "secret"},
		}
	}

	newMachine := func(name string) *hearthrackv1beta1.HearthMachine {
		return &hearthrackv1beta1.HearthMachine{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: hearthrackv1beta1.HearthMachineSpec{
				BMC: hearthrackv1beta1.BMCSpec{
					Address:        "192.0.2.60",
					CredentialsRef: name + "-creds",
					TLS:            hearthrackv1beta1.BMCTLSSpec{InsecureSkipVerify: true},
				},
			},
		}
	}

	BeforeEach(func() {
		fake = &fakeRedfish{snapshot: &redfish.Snapshot{
			PowerState: "On",
			// PostState/SensorsTrustworthy stand in for a fully booted,
			// finished-POST machine — the shape every controller spec except
			// the Finding 1 one below has always assumed. See
			// internal/redfish.Snapshot.SensorsTrustworthy: false is what a
			// zero-value Snapshot would carry, which would make every
			// existing "reads its Sensors" assertion below fail against
			// applySnapshot's new clearing branch for the wrong reason.
			PostState:          "InPostDiscoveryComplete",
			SensorsTrustworthy: true,
			IndicatorLED:       "Off",
			Inventory: redfish.Inventory{
				Model:          "ProLiant ML350 Gen9",
				SerialNumber:   "CZJ1234567",
				TotalMemoryGiB: 64,
			},
			Sensors: redfish.Sensors{
				Temperatures:       []redfish.Temperature{{Name: "01-Inlet Ambient", Celsius: 22, Health: "OK"}},
				PowerConsumedWatts: 118,
			},
			Log:       []redfish.LogEntry{{ID: "3", Severity: "Critical", Message: "Fan 3 Failed"}},
			LogTotal:  3,
			LogCounts: map[string]int{"Critical": 1, "Warning": 1, "OK": 1},
		}}
		r = &HearthMachineReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
			// Task 5's power path emits Events. A nil Recorder panics there,
			// and the panic would surface three tasks after the omission.
			Recorder: record.NewFakeRecorder(32),
			NewClient: func(context.Context, client.Client, string, hearthrackv1beta1.BMCSpec) (redfish.Client, error) {
				return fake, nil
			},
		}
	})

	It("writes what it read, with the time it read it", func() {
		// Named fm-probed, not fm-ok: hearthmachine_v1beta1_schema_test.go
		// creates and deletes its own "fm-ok" in this same "default"
		// namespace, and this spec's object is never deleted (a controller
		// spec wants it to persist so Reconcile can read/write status). Two
		// specs both claiming "fm-ok" is a real, seed-dependent collision —
		// AlreadyExists whenever ginkgo's random order runs this spec first —
		// not a hypothetical one; a different name is the whole fix.
		Expect(k8sClient.Create(ctx, newSecret("fm-probed-creds"))).To(Succeed())
		fm := newMachine("fm-probed")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())

		res, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-probed", Namespace: "default"}})
		Expect(err).NotTo(HaveOccurred())
		expectProbeInterval(res.RequeueAfter, 60*time.Second)

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "fm-probed", Namespace: "default"}, &got)).To(Succeed())
		Expect(got.Status.PowerState).To(Equal("On"))
		Expect(got.Status.Inventory).NotTo(BeNil())
		Expect(got.Status.Inventory.SerialNumber).To(Equal("CZJ1234567"))
		Expect(got.Status.Sensors.PowerConsumedWatts).To(BeNumerically("==", 118))
		Expect(got.Status.EventLogTotal).To(BeNumerically("==", 3))
		Expect(got.Status.EventLogCounts).To(HaveKeyWithValue("Critical", int32(1)))
		Expect(got.Status.LastProbeAt).NotTo(BeNil())
		Expect(meta.IsStatusConditionTrue(got.Status.Conditions, "Reachable")).To(BeTrue())
	})

	// Finding 1 (internal/redfish/client.go): the captured iLO4 replays a
	// cached sensor reading as live regardless of power state. This is the
	// discriminating test named in the brief: it drives a snapshot with
	// SensorsTrustworthy false but non-empty Sensors — the exact shape a
	// pre-fix applySnapshot would render as a plausible, healthy reading —
	// and proves the controller clears it instead. It fails on the pre-fix
	// code (the clearing branch removed) exactly as
	// setcondition_regression_test.go's sibling specs do for their own
	// defects: see task-6b-report.md for the recorded red/green runs.
	It("clears untrustworthy sensors instead of storing a stale reading beside a caveat", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-untrusted-creds"))).To(Succeed())
		fm := newMachine("fm-untrusted")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-untrusted", Namespace: "default"}}

		// First probe: trustworthy, so SensorsValidAt gets set. This is the
		// value the second (untrustworthy) probe must leave untouched.
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		var afterFirst hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &afterFirst)).To(Succeed())
		Expect(afterFirst.Status.Sensors).NotTo(BeNil())
		Expect(afterFirst.Status.SensorsValidAt).NotTo(BeNil())
		firstValidAt := afterFirst.Status.SensorsValidAt.DeepCopy()

		// Second probe: powered off, mid-POST-shaped — SensorsTrustworthy
		// false — but the fake still hands back a full, plausible-looking
		// Sensors block, exactly as the real BMC does (Finding 1's captures:
		// CPU1 at 40C, Status.State Enabled, whichever power state).
		fake.snapshot.PowerState = "Off"
		fake.snapshot.PostState = "PowerOff"
		fake.snapshot.SensorsTrustworthy = false
		fake.snapshot.Sensors = redfish.Sensors{
			Temperatures: []redfish.Temperature{{Name: "02-CPU 1", Celsius: 40, Health: "OK"}},
		}
		time.Sleep(time.Millisecond) // guarantee SensorsValidAt would move if the bug reintroduces itself

		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(got.Status.Sensors).To(BeNil())
		Expect(got.Status.PostState).To(Equal("PowerOff"))
		Expect(got.Status.PowerState).To(Equal("Off"))
		Expect(got.Status.SensorsValidAt.Time).To(BeTemporally("==", firstValidAt.Time))
		// LastProbeAt still advances: the probe succeeded and read the
		// machine, it just didn't read trustworthy sensors.
		Expect(got.Status.LastProbeAt).NotTo(BeNil())
	})

	It("keeps the last reading when a probe fails, and says why", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-flap-creds"))).To(Succeed())
		fm := newMachine("fm-flap")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-flap", Namespace: "default"}}

		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		fake.probeErr = redfish.ErrTLS
		res, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(5 * time.Minute))

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		cond := meta.FindStatusCondition(got.Status.Conditions, "Reachable")
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("TLSError"))
		// The last good reading survives, because the screen shows it beside
		// its age rather than showing nothing.
		Expect(got.Status.Inventory).NotTo(BeNil())
		Expect(got.Status.Inventory.SerialNumber).To(Equal("CZJ1234567"))
	})

	It("distinguishes an authentication failure from a TLS one", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-auth-creds"))).To(Succeed())
		Expect(k8sClient.Create(ctx, newMachine("fm-auth"))).To(Succeed())
		fake.probeErr = redfish.ErrAuth

		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-auth", Namespace: "default"}}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(meta.FindStatusCondition(got.Status.Conditions, "Reachable").Reason).To(Equal("AuthFailed"))
	})

	It("reports a missing credentials Secret without contacting anything", func() {
		Expect(k8sClient.Create(ctx, newMachine("fm-nosecret"))).To(Succeed())
		r.NewClient = func(context.Context, client.Client, string, hearthrackv1beta1.BMCSpec) (redfish.Client, error) {
			return nil, errors.New("secrets \"fm-nosecret-creds\" not found")
		}

		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-nosecret", Namespace: "default"}}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		cond := meta.FindStatusCondition(got.Status.Conditions, "Reachable")
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("CredentialsUnavailable"))
	})

	It("truncates the retained log to the schema's cap, keeping the newest entries", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-long-creds"))).To(Succeed())
		Expect(k8sClient.Create(ctx, newMachine("fm-long"))).To(Succeed())
		// internal/redfish hands the controller Log sorted newest-first
		// (decode.go's readLog sorts by Created.After), so index 0 here
		// stands in for "just happened" and Created strictly decreases as
		// the index rises, exactly like the real client's output. A test
		// that only counted survivors would pass whichever end got kept;
		// asserting which IDs survive is what makes this discriminating.
		entries := make([]redfish.LogEntry, 0, 40)
		now := time.Now()
		for i := range 40 {
			entries = append(entries, redfish.LogEntry{
				ID:       strconv.Itoa(i),
				Severity: "OK",
				Message:  "m",
				Created:  now.Add(-time.Duration(i) * time.Minute),
			})
		}
		fake.snapshot.Log = entries

		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-long", Namespace: "default"}}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(got.Status.EventLog).To(HaveLen(25))
		// The retained window is the 25 newest, not the 25 oldest: index 0
		// ("just happened") survives, and index 24 (the 25th newest) is the
		// last one kept — index 25 onward (older) does not survive.
		Expect(got.Status.EventLog[0].ID).To(Equal("0"))
		Expect(got.Status.EventLog[24].ID).To(Equal("24"))
	})

	// EventLogEntry.Message carries a MaxLength=512: without mapEventLog
	// truncating it first, one over-long BMC message would make the
	// apiserver reject this whole status Patch. Proven against envtest, not
	// truncateString in isolation.
	It("truncates an over-long event log message instead of failing the whole status write", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-longmsg-creds"))).To(Succeed())
		Expect(k8sClient.Create(ctx, newMachine("fm-longmsg"))).To(Succeed())
		fake.snapshot.Log = []redfish.LogEntry{{
			ID:       "1",
			Severity: "Warning",
			Message:  strings.Repeat("x", 600),
			Created:  time.Now(),
		}}

		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-longmsg", Namespace: "default"}}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(got.Status.EventLog).To(HaveLen(1))
		Expect(got.Status.EventLog[0].Message).To(HaveLen(512))
	})

	It("reports a timeout distinctly from other probe failures", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-timeout-creds"))).To(Succeed())
		Expect(k8sClient.Create(ctx, newMachine("fm-timeout"))).To(Succeed())
		fake.probeErr = fakeTimeoutError{}

		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-timeout", Namespace: "default"}}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(meta.FindStatusCondition(got.Status.Conditions, "Reachable").Reason).To(Equal("Timeout"))
	})

	It("falls back to ProbeFailed for an error none of the sentinels explain", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-unknown-creds"))).To(Succeed())
		Expect(k8sClient.Create(ctx, newMachine("fm-unknown"))).To(Succeed())
		fake.probeErr = errors.New("boom")

		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-unknown", Namespace: "default"}}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(meta.FindStatusCondition(got.Status.Conditions, "Reachable").Reason).To(Equal("ProbeFailed"))
	})

	It("executes a request whose timestamp is newer than the last action", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-pwr-creds"))).To(Succeed())
		fm := newMachine("fm-pwr")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-pwr", Namespace: "default"}}

		fm.Spec.PowerRequest = &hearthrackv1beta1.PowerRequestSpec{
			Action:      hearthrackv1beta1.PowerActionGracefulShutdown,
			RequestedAt: metav1.Now(),
		}
		Expect(k8sClient.Update(ctx, fm)).To(Succeed())

		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.resets).To(Equal([]string{"GracefulShutdown"}))

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(got.Status.LastPowerAction).To(Equal("GracefulShutdown"))
		Expect(got.Status.LastPowerActionAt).NotTo(BeNil())
	})

	// The guard, and the reason the field is a timestamp rather than a desired
	// state: a second reconcile of the same object must not shut the machine
	// down twice.
	It("does not repeat an action on the next reconcile", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-once-creds"))).To(Succeed())
		fm := newMachine("fm-once")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-once", Namespace: "default"}}

		fm.Spec.PowerRequest = &hearthrackv1beta1.PowerRequestSpec{
			Action:      hearthrackv1beta1.PowerActionForceRestart,
			RequestedAt: metav1.Now(),
		}
		Expect(k8sClient.Update(ctx, fm)).To(Succeed())

		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		Expect(fake.resets).To(HaveLen(1))
	})

	It("ignores a request older than the last action it performed", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-stale-creds"))).To(Succeed())
		fm := newMachine("fm-stale")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-stale", Namespace: "default"}}

		now := metav1.Now()
		earlier := metav1.NewTime(now.Add(-time.Hour))

		var stored hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &stored)).To(Succeed())
		stored.Status.LastPowerActionAt = &now
		Expect(k8sClient.Status().Update(ctx, &stored)).To(Succeed())

		Expect(k8sClient.Get(ctx, req.NamespacedName, &stored)).To(Succeed())
		stored.Spec.PowerRequest = &hearthrackv1beta1.PowerRequestSpec{
			Action:      hearthrackv1beta1.PowerActionForceOff,
			RequestedAt: earlier,
		}
		Expect(k8sClient.Update(ctx, &stored)).To(Succeed())

		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.resets).To(BeEmpty())
	})

	It("routes the non-power actions to their own calls", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-led-creds"))).To(Succeed())
		fm := newMachine("fm-led")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-led", Namespace: "default"}}

		fm.Spec.PowerRequest = &hearthrackv1beta1.PowerRequestSpec{
			Action:      hearthrackv1beta1.PowerActionIndicatorLedOn,
			RequestedAt: metav1.Now(),
		}
		Expect(k8sClient.Update(ctx, fm)).To(Succeed())
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.ledCalls).To(Equal([]bool{true}))
		Expect(fake.resets).To(BeEmpty())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		got.Spec.PowerRequest = &hearthrackv1beta1.PowerRequestSpec{
			Action:      hearthrackv1beta1.PowerActionClearSEL,
			RequestedAt: metav1.NewTime(time.Now().Add(time.Second)),
		}
		Expect(k8sClient.Update(ctx, &got)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.clearLog).To(Equal(1))
	})

	// The defect this guards against: lastPowerActionAt advances on failure
	// too (deliberately — see runPowerRequest), and the Warning Event that
	// also carries the failure ages out within the hour. Without
	// LastPowerActionError, an operator looking at the object later sees
	// "ForceOff at <time>" and nothing else — indistinguishable from a
	// success. This spec fails on the pre-fix code: it doesn't set the
	// field, so the first Expect on it fails.
	It("records why a power action failed, and clears the record on the next success", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-pwr-err-creds"))).To(Succeed())
		fm := newMachine("fm-pwr-err")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-pwr-err", Namespace: "default"}}

		fake.resetErr = errors.New("BMC rejected the reset")
		fm.Spec.PowerRequest = &hearthrackv1beta1.PowerRequestSpec{
			Action:      hearthrackv1beta1.PowerActionForceOff,
			RequestedAt: metav1.Now(),
		}
		Expect(k8sClient.Update(ctx, fm)).To(Succeed())

		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.resets).To(Equal([]string{"ForceOff"}))

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		// The action is recorded as having happened, even though it failed:
		// that is the point of the timestamp guard (see runPowerRequest) —
		// but it means the error has to live somewhere durable too.
		Expect(got.Status.LastPowerAction).To(Equal("ForceOff"))
		Expect(got.Status.LastPowerActionAt).NotTo(BeNil())
		Expect(got.Status.LastPowerActionError).To(ContainSubstring("BMC rejected the reset"))

		// A second, newer request that succeeds clears the earlier failure.
		got.Spec.PowerRequest = &hearthrackv1beta1.PowerRequestSpec{
			Action:      hearthrackv1beta1.PowerActionForceOff,
			RequestedAt: metav1.NewTime(time.Now().Add(time.Second)),
		}
		Expect(k8sClient.Update(ctx, &got)).To(Succeed())

		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.resets).To(Equal([]string{"ForceOff", "ForceOff"}))

		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(got.Status.LastPowerActionError).To(BeEmpty())
	})

	// The CRD's +kubebuilder:validation:Enum on PowerAction makes an
	// out-of-enum value unreachable through the API server (envtest enforces
	// it, same as a real apiserver would), so this drives runPowerRequest
	// directly rather than through k8sClient.Update, to prove the default
	// branch of the action switch runs without panicking at least once.
	It("records an out-of-enum action instead of panicking", func() {
		fm := newMachine("fm-badaction")
		fm.Spec.PowerRequest = &hearthrackv1beta1.PowerRequestSpec{
			Action:      hearthrackv1beta1.PowerAction("Frobnicate"),
			RequestedAt: metav1.Now(),
		}

		acted := r.runPowerRequest(ctx, fm, fake)
		Expect(acted).To(BeTrue())
		Expect(fm.Status.LastPowerActionError).To(ContainSubstring("Frobnicate"))
		Expect(fake.resets).To(BeEmpty())
		Expect(fake.clearLog).To(Equal(0))
		Expect(fake.ledCalls).To(BeEmpty())
	})

	// Task 2 (storage lot 3) carries the BMC's drive fields, including the
	// join key against the node's own kernel-reported disks, up through
	// mapInventory. hearthmachine_v1beta1_schema_test.go proves the CRD
	// preserves those fields once they're in status, but it writes status
	// directly (Status().Update), never through Reconcile — so it cannot
	// tell whether the controller's mapping actually fills them in. This
	// spec is the one that can: it drives a real Reconcile off a fake
	// Redfish snapshot and checks what lands in status. Values are the ones
	// captured off the real ML350 G9 (see internal/redfish's
	// SmartStorage tests), so this doubles as documentation of the shape.
	It("maps every drive field the BMC provides through Reconcile, not just the ones present before this task", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-drives-creds"))).To(Succeed())
		fm := newMachine("fm-drives")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())

		fake.snapshot.Inventory.Drives = []redfish.Drive{{
			Name:          "2I:6:8",
			Model:         "MM1000GFJTE",
			SizeGB:        1000,
			Protocol:      "SATA",
			Health:        "OK",
			SerialNumber:  "HDDTST05",
			Location:      "2I:6:8",
			MediaType:     "HDD",
			StatusReasons: []string{"None"},
		}}

		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-drives", Namespace: "default"}}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(got.Status.Inventory).NotTo(BeNil())
		Expect(got.Status.Inventory.Drives).To(HaveLen(1))
		d := got.Status.Inventory.Drives[0]
		// Each field gets its own expectation, not a single struct
		// equality: this test's job is to say which field the mapping
		// dropped, not merely that "the drive is wrong".
		Expect(d.Name).To(Equal("2I:6:8"))
		Expect(d.Model).To(Equal("MM1000GFJTE"))
		Expect(d.SizeGB).To(BeNumerically("==", 1000))
		Expect(d.Protocol).To(Equal("SATA"))
		Expect(d.Health).To(Equal("OK"))
		// The serial is the join key: a mapping that drops it silently
		// makes every divergence in a later task's internal/storage.Join
		// read as an unidentified, plausible-looking disk.
		Expect(d.SerialNumber).To(Equal("HDDTST05"))
		Expect(d.Location).To(Equal("2I:6:8"))
		Expect(d.MediaType).To(Equal("HDD"))
		Expect(d.StatusReasons).To(Equal([]string{"None"}))
	})

	// Storage diagnostic lot 2: the drive's firmware/speed/link and nullable
	// counters, and the array controller, must reach status through
	// Reconcile. A nil counter must stay nil (absent from status), never
	// become a 0 the screens would render as a reading.
	It("maps the lot 2 drive fields and storage controllers through Reconcile", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-lot2-creds"))).To(Succeed())
		fm := newMachine("fm-lot2")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())

		temp, hours := int32(38), int32(41234)
		fake.snapshot.Inventory.Drives = []redfish.Drive{
			{
				Name: "1I:1:1", Location: "1I:1:1", SerialNumber: "SER0001",
				Firmware: "FW01", RotationSpeedRPM: 10000, LinkSpeedMbps: 12000,
				TemperatureCelsius: &temp, PowerOnHours: &hours,
			},
			{Name: "1I:1:2", Location: "1I:1:2", SerialNumber: "SER0002", Firmware: "FW02"},
		}
		fake.snapshot.Inventory.StorageControllers = []redfish.StorageController{{
			Location: "Slot 9", Model: "Fake Array Controller", Firmware: "1.23",
			Health: "Warning", BackupPowerStatus: "Failed", CacheStatus: "OK",
		}}

		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-lot2", Namespace: "default"}}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(got.Status.Inventory).NotTo(BeNil())
		Expect(got.Status.Inventory.Drives).To(HaveLen(2))
		d := got.Status.Inventory.Drives[0]
		Expect(d.Firmware).To(Equal("FW01"))
		Expect(d.RotationSpeedRPM).To(BeNumerically("==", 10000))
		Expect(d.LinkSpeedMbps).To(BeNumerically("==", 12000))
		Expect(d.TemperatureCelsius).To(HaveValue(BeNumerically("==", 38)))
		Expect(d.PowerOnHours).To(HaveValue(BeNumerically("==", 41234)))
		Expect(d.SSDEnduranceUsedPercent).To(BeNil())
		unreported := got.Status.Inventory.Drives[1]
		Expect(unreported.TemperatureCelsius).To(BeNil())
		Expect(unreported.PowerOnHours).To(BeNil())

		Expect(got.Status.Inventory.StorageControllers).To(Equal([]hearthrackv1beta1.StorageControllerInfo{{
			Location: "Slot 9", Model: "Fake Array Controller", Firmware: "1.23",
			Health: "Warning", BackupPowerStatus: "Failed", CacheStatus: "OK",
		}}))
	})

	It("reconciles a BMC with no SmartStorage tree without error, leaving drives empty", func() {
		Expect(k8sClient.Create(ctx, newSecret("fm-nodrives-creds"))).To(Succeed())
		fm := newMachine("fm-nodrives")
		Expect(k8sClient.Create(ctx, fm)).To(Succeed())
		// fake.snapshot.Inventory.Drives is left at its BeforeEach zero
		// value (nil): the normal shape for a BMC with no SmartStorage tree
		// (internal/redfish tolerates the not-found there instead of
		// failing the probe). A mapping that panics or errors on a nil
		// slice would break every non-HPE machine.

		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "fm-nodrives", Namespace: "default"}}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		var got hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, req.NamespacedName, &got)).To(Succeed())
		Expect(got.Status.Inventory).NotTo(BeNil())
		Expect(got.Status.Inventory.Drives).To(BeEmpty())
	})

	// HearthMachine.status now has two independent writers: this reconciler
	// (inventory, sensors, power state, the event log) and the node agent
	// (status.storage, via agent.PatchObservedDisks). This spec exists
	// because internal/agent/status.go documents exactly this failure mode
	// for NodeTuning: a status merge patch built from a stale copy of the
	// object reverts everything the other writer put there, because a JSON
	// merge patch replaces an array wholesale.
	//
	// Writing the two halves as two sequential Go statements — create,
	// then k8sClient.Status().Update, then agent.PatchObservedDisks — was
	// tried first and does not prove anything: the agent's internal List
	// always runs strictly after the controller's Update has already
	// committed, so it never observes a stale snapshot no matter how the
	// patch precondition is implemented. Verified directly: that version
	// stayed green against a deliberately weakened PatchObservedDisks
	// (plain client.MergeFrom(base), no resourceVersion precondition, List
	// hoisted out of the retry loop) — see task-5-report.md for the
	// mutation run. The window this test exists to prove safe only exists
	// if the controller's write lands *between* the agent's List and its
	// Patch, so it is injected there directly: a client.WithWatch on the
	// same envtest API server, wrapped so its List call performs the
	// controller's Status().Update as a side effect immediately after
	// reading — the exact ordering PatchObservedDisks' doc comment
	// describes, made deterministic instead of hoped-for.
	It("l'agent ecrit ses disques sans effacer l'inventaire BMC", func() {
		m := newMachine("two-writers")
		m.Spec.NodeRef = "node-two-writers"
		Expect(k8sClient.Create(ctx, m)).To(Succeed())
		// Status is left at its zero value here on purpose: the controller's
		// write happens inside the racing client below, in the window
		// between the agent's read and its patch, not before either.

		wc, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme.Scheme})
		Expect(err).NotTo(HaveOccurred())

		var controllerWroteOnce bool
		racing := interceptor.NewClient(wc, interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				// The agent's real read, exactly as it happens without the
				// interceptor.
				if err := c.List(ctx, list, opts...); err != nil {
					return err
				}
				if controllerWroteOnce {
					// A retry's re-read must see the controller's write as
					// settled, not trigger a second one.
					return nil
				}
				controllerWroteOnce = true

				// The controller's half, landing in the window between the
				// agent's List (just above) and its Patch (about to
				// happen). Read-modify-write against k8sClient, not racing,
				// exactly like a real reconciler.
				var fresh hearthrackv1beta1.HearthMachine
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(m), &fresh)).To(Succeed())
				fresh.Status.Inventory = &hearthrackv1beta1.MachineInventory{
					Model:  "ProLiant ML350 Gen9",
					Drives: []hearthrackv1beta1.DriveInfo{{SerialNumber: "HDDTST05", Location: "2I:6:8", SizeGB: 1000}},
				}
				fresh.Status.PowerState = "On"
				Expect(k8sClient.Status().Update(ctx, &fresh)).To(Succeed())
				return nil
			},
		})

		// The agent's half, reading through the racing client so its List
		// genuinely precedes the controller's write above.
		Expect(agent.PatchObservedDisks(ctx, racing, "node-two-writers",
			[]hearthrackv1beta1.ObservedDisk{{Path: "/dev/sdc", SerialNumber: "HDDTST01", SizeGB: 1200, Occupancy: "free"}},
		)).To(Succeed())

		var back hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(m), &back)).To(Succeed())

		// Both halves survive.
		Expect(back.Status.PowerState).To(Equal("On"))
		Expect(back.Status.Inventory).NotTo(BeNil())
		Expect(back.Status.Inventory.Drives).To(HaveLen(1), "the agent's patch replaced the BMC drive list")
		Expect(back.Status.Storage).NotTo(BeNil())
		Expect(back.Status.Storage.Observed).To(HaveLen(1))
		Expect(back.Status.Storage.ObservedAt).NotTo(BeNil())

		// This is the assertion that actually discriminates a stale read
		// from a fresh one: the join is computed at patch-construction
		// time from status.inventory.drives, so if the agent's snapshot
		// predates the controller's write, this comes back with only the
		// os-only divergence (1), the BMC side having been read as empty.
		// Only a fresh re-read (RetryOnConflict redoing the List after the
		// optimistic-lock conflict) sees the BMC's HDDTST05 and reports
		// both sides: bmc-only and os-only.
		Expect(back.Status.Storage.Divergences).To(HaveLen(2))
	})

	// The local-storage schema as the apiserver enforces it: a full,
	// realistic payload (every stack, every enum state) must be accepted,
	// and a state outside the enum refused — the agent's whole storage
	// write rides on this.
	It("accepte les piles locales publiees par l'agent, refuse un etat hors enum", func() {
		m := newMachine("local-stacks")
		m.Spec.NodeRef = "node-local-stacks"
		Expect(k8sClient.Create(ctx, m)).To(Succeed())

		frag, capPct, scrubErr := int32(12), int32(31), int32(2)
		local := &hearthrackv1beta1.LocalStorage{
			ZFS: hearthrackv1beta1.ZFSStatus{
				State: hearthrackv1beta1.StackPresent,
				Pools: []hearthrackv1beta1.ZPool{{
					Name: "data", Health: "DEGRADED", SizeBytes: 15994458210304, AllocatedBytes: 5000000000000,
					FreeBytes: 10994458210304, FragmentationPercent: &frag, CapacityPercent: &capPct,
					Scan: "scrub repaired 0B in 05:12:44 with 2 errors on Sun Sep 14 00:24:01 2026", ScrubErrors: &scrubErr,
					LastScrub: "Sun Sep 14 00:24:01 2026", Errors: "No known data errors",
					Vdevs: []hearthrackv1beta1.ZVdev{
						{Name: "raidz1-0", Depth: 0, State: "DEGRADED"},
						{Name: "/dev/disk/by-id/ata-HDD4T_SER-Z1-part1", Depth: 1, State: "FAULTED", ReadErrors: 12, ChecksumErrors: 1200, Note: "too many errors"},
					},
				}},
				Datasets: []hearthrackv1beta1.ZFSDataset{{Name: "data", Type: "filesystem", UsedBytes: 1, AvailBytes: 2, ReferBytes: 3, MountPoint: "/data"}},
			},
			MD: hearthrackv1beta1.MDStatus{State: hearthrackv1beta1.StackPresent, Arrays: []hearthrackv1beta1.MDArray{{
				Name: "md0", Level: "raid1", State: "active", RaidDisks: 2, ActiveDisks: 1, Slots: "U_", Degraded: true,
				Sync: "recovery 8.5%", Members: []hearthrackv1beta1.MDMember{{Device: "sdd2", Serial: "SER-SSD2"}, {Device: "sdc2", Failed: true}},
			}}},
			LVM: hearthrackv1beta1.LVMStatus{State: hearthrackv1beta1.StackAbsent},
		}
		Expect(agent.PatchObservedStorage(ctx, k8sClient, "node-local-stacks",
			[]hearthrackv1beta1.ObservedDisk{{Path: "/dev/sdd", SerialNumber: "SER-SSD2", SizeGB: 1024, Occupancy: "md-member"}}, local, nil,
		)).To(Succeed())

		var back hearthrackv1beta1.HearthMachine
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(m), &back)).To(Succeed())
		Expect(back.Status.Storage.Local).NotTo(BeNil())
		Expect(back.Status.Storage.Local.ZFS.Pools[0].Vdevs).To(HaveLen(2))
		Expect(back.Status.Storage.Local.MD.Arrays[0].Degraded).To(BeTrue())
		Expect(back.Status.Storage.Local.LVM.State).To(Equal(hearthrackv1beta1.StackAbsent))

		bad := local.DeepCopy()
		bad.LVM.State = "unknown"
		err := agent.PatchObservedStorage(ctx, k8sClient, "node-local-stacks", nil, bad, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("lvm.state"))
	})

	It("refuse d'ecrire quand aucune HearthMachine ne nomme ce noeud", func() {
		err := agent.PatchObservedDisks(ctx, k8sClient, "node-that-no-machine-claims",
			[]hearthrackv1beta1.ObservedDisk{{Path: "/dev/sda", SerialNumber: "X1", SizeGB: 1, Occupancy: "free"}})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no HearthMachine"))
	})
})
