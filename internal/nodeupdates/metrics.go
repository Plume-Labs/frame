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

package nodeupdates

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	descPending = prometheus.NewDesc("hearthrack_node_update_pending",
		"An installed package with a newer candidate (1 per package).",
		[]string{"node", "package", "installed", "candidate", "security"}, nil)
	descHeld = prometheus.NewDesc("hearthrack_node_update_held",
		"A package on hold in dpkg (1 per package).", []string{"node", "package"}, nil)
	descInstalled = prometheus.NewDesc("hearthrack_node_package_installed",
		"Installed version of a watched package (1 per package).", []string{"node", "package", "version"}, nil)
	descWatched = prometheus.NewDesc("hearthrack_node_package_watched",
		"A package of the watched list this reading looked up, installed or not (1 per package).", []string{"node", "package"}, nil)
	descReboot = prometheus.NewDesc("hearthrack_node_reboot_required",
		"1 when the node needs a reboot: a newer kernel installed, or libc6, dbus, a microcode or a kernel image upgraded since boot.", []string{"node"}, nil)
	descListsAge = prometheus.NewDesc("hearthrack_node_apt_lists_age_seconds",
		"Age of the oldest security index on the node, from its publication.", []string{"node"}, nil)
	descSuccess = prometheus.NewDesc("hearthrack_node_updates_read_success",
		"1 when the last reading of pending updates succeeded, 0 otherwise.", []string{"node"}, nil)
)

// Exporter serves the last Report. Each scrape is built from one snapshot, so a
// package upgraded since the previous reading has no series left behind.
type Exporter struct {
	Node string
	Now  func() time.Time

	mu sync.Mutex
	r  *Report
}

// Set replaces the snapshot.
func (e *Exporter) Set(r Report) {
	e.mu.Lock()
	e.r = &r
	e.mu.Unlock()
}

// Describe sends nothing: the exporter is an unchecked collector.
func (e *Exporter) Describe(chan<- *prometheus.Desc) {}

// Collect implements prometheus.Collector.
func (e *Exporter) Collect(ch chan<- prometheus.Metric) {
	e.mu.Lock()
	r := e.r
	e.mu.Unlock()
	if r == nil {
		return // nothing read yet: no series is not "zero pending"
	}
	g := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, append([]string{e.Node}, labels...)...)
	}
	if r.Reboot != nil {
		g(descReboot, b2f(*r.Reboot))
	}
	if !r.ListsTime.IsZero() {
		g(descListsAge, e.Now().Sub(r.ListsTime).Seconds())
	}
	if r.Err != nil {
		g(descSuccess, 0)
		return
	}
	g(descSuccess, 1)
	for _, p := range r.Pending {
		g(descPending, 1, p.Name, p.Installed, p.Candidate, boolLabel(p.Security))
	}
	for _, n := range r.Held {
		g(descHeld, 1, n)
	}
	seen := map[string]bool{} // a name listed twice must not give two identical series
	for _, n := range r.Watched {
		if !seen[n] {
			seen[n] = true
			g(descWatched, 1, n)
		}
	}
	for n, v := range r.Installed {
		g(descInstalled, 1, n, v)
	}
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func boolLabel(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
