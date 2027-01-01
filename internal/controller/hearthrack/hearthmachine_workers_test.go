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
	"fmt"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	"github.com/hearthrack/hearthrack/internal/redfish"
)

// expectProbeInterval checks a successful-probe requeue: never under the
// interval (the per-BMC rate floor), stretched by at most probeJitter.
func expectProbeInterval(got, want time.Duration) {
	GinkgoHelper()
	Expect(got).To(BeNumerically(">=", want))
	Expect(got).To(BeNumerically("<=", want+time.Duration(probeJitter*float64(want))))
}

// bmcTracker counts, per BMC address, the calls in flight at once.
type bmcTracker struct {
	mu        sync.Mutex
	inFlight  map[string]int
	maxPerBMC map[string]int
	total     int
	maxTotal  int
}

func (t *bmcTracker) enter(addr string) {
	t.mu.Lock()
	t.inFlight[addr]++
	t.total++
	t.maxPerBMC[addr] = max(t.maxPerBMC[addr], t.inFlight[addr])
	t.maxTotal = max(t.maxTotal, t.total)
	t.mu.Unlock()
	time.Sleep(30 * time.Millisecond) // long enough for an unlocked call to overlap
	t.mu.Lock()
	t.inFlight[addr]--
	t.total--
	t.mu.Unlock()
}

// trackedRedfish is a goroutine-safe fake: every call that would reach the
// BMC goes through the tracker.
type trackedRedfish struct {
	addr string
	t    *bmcTracker
}

func (f *trackedRedfish) Probe(context.Context) (*redfish.Snapshot, error) {
	f.t.enter(f.addr)
	return &redfish.Snapshot{PowerState: "On"}, nil
}
func (f *trackedRedfish) Reset(context.Context, string) error         { f.t.enter(f.addr); return nil }
func (f *trackedRedfish) ClearLog(context.Context) error              { f.t.enter(f.addr); return nil }
func (f *trackedRedfish) Logout(context.Context) error                { f.t.enter(f.addr); return nil }
func (f *trackedRedfish) SetIndicatorLED(context.Context, bool) error { f.t.enter(f.addr); return nil }

var _ = Describe("HearthMachine concurrent workers", func() {
	It("probes machines in parallel but never one BMC twice at once", func() {
		const shared = "192.0.2.50"
		addrs := []string{shared, shared, "192.0.2.51", "192.0.2.52", "192.0.2.53", "192.0.2.54"}
		tracker := &bmcTracker{inFlight: map[string]int{}, maxPerBMC: map[string]int{}}
		r := &HearthMachineReconciler{
			Client:   k8sClient,
			Scheme:   k8sClient.Scheme(),
			Recorder: record.NewFakeRecorder(256),
			// A new fake per pass is never SameTarget as the held one, so every
			// pass also logs the previous client out: logouts are tracked too.
			NewClient: func(_ context.Context, _ client.Client, _ string, bmc hearthrackv1beta1.BMCSpec) (redfish.Client, error) {
				return &trackedRedfish{addr: bmc.Address, t: tracker}, nil
			},
		}
		reqs := make([]ctrl.Request, len(addrs))
		for i, addr := range addrs {
			name := fmt.Sprintf("fm-workers-%d", i)
			Expect(k8sClient.Create(ctx, &hearthrackv1beta1.HearthMachine{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
				Spec: hearthrackv1beta1.HearthMachineSpec{BMC: hearthrackv1beta1.BMCSpec{
					Address: addr, CredentialsRef: "unused-the-client-is-faked",
					TLS: hearthrackv1beta1.BMCTLSSpec{InsecureSkipVerify: true},
				}},
			})).To(Succeed())
			reqs[i] = ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: "default"}}
		}

		// One goroutine per key, as the workqueue guarantees: distinct keys in
		// parallel, one key never twice at once.
		var wg sync.WaitGroup
		results := make([][]ctrl.Result, len(reqs))
		errs := make([]error, len(reqs))
		for i, req := range reqs {
			wg.Go(func() {
				defer GinkgoRecover()
				for range 3 {
					res, err := r.Reconcile(ctx, req)
					if err != nil {
						errs[i] = err
						return
					}
					results[i] = append(results[i], res)
				}
			})
		}
		wg.Wait()

		for i := range reqs {
			Expect(errs[i]).NotTo(HaveOccurred())
			for _, res := range results[i] {
				Expect(res.Priority).NotTo(BeNil())
				Expect(*res.Priority).To(BeNumerically("<", 0),
					"a periodic probe must yield to a spec change, queued at priority 0")
			}
		}
		for addr, n := range tracker.maxPerBMC {
			Expect(n).To(Equal(1), "calls in flight at once on BMC %s", addr)
		}
		Expect(tracker.maxTotal).To(BeNumerically(">", 1), "machines on different BMCs must run in parallel")
		Expect(tracker.total).To(BeZero())
	})

	It("locks one IP however it is spelled, and defaults the worker count", func() {
		Expect(bmcKey("::ffff:192.0.2.50")).To(Equal(bmcKey("192.0.2.50")))
		Expect(bmcKey("2001:DB8::1")).To(Equal(bmcKey("2001:db8::1")))
		Expect((&HearthMachineReconciler{}).workers()).To(Equal(DefaultProbeWorkers))
		Expect((&HearthMachineReconciler{Workers: 16}).workers()).To(Equal(16))
	})
})
