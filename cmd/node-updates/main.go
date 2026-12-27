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

// Command node-updates publishes, as Prometheus metrics, what waits to be
// updated on the node it runs on: pending packages, held packages, whether a
// reboot is needed and the age of the security indexes
// (docs/specs/2026-12-26-mises-a-jour-des-noeuds.md).
//
// It reads the host's dpkg and apt state from read-only mounts under /host and
// runs one fixed command, a simulated `apt-get dist-upgrade`. It downloads
// nothing, writes nothing on the host and holds no Kubernetes credential.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/hearthrack/hearthrack/internal/nodeupdates"
)

const (
	// hostRoot is where the DaemonSet mounts the host's paths. A constant:
	// nothing from outside the binary reaches apt's arguments.
	hostRoot    = "/host"
	imageStatus = "/var/lib/dpkg/status"
	readTimeout = 5 * time.Minute
)

func main() {
	var (
		addr     string
		watched  string
		interval time.Duration
	)
	flag.StringVar(&addr, "metrics-bind-address", ":9478", "Address /metrics is served on.")
	flag.StringVar(&watched, "watched", "/etc/node-updates/watched",
		"File listing the packages whose installed version is published, one per line.")
	flag.DurationVar(&interval, "interval", time.Hour, "Time between two readings.")
	flag.Parse()

	node := os.Getenv("NODE_NAME")
	if errs := validation.IsDNS1123Subdomain(node); len(errs) > 0 || interval < time.Minute {
		slog.Error("NODE_NAME must be a node name and the interval at least a minute", "node", node, "interval", interval)
		os.Exit(2)
	}

	exp := &nodeupdates.Exporter{Node: node, Now: time.Now}
	reg := prometheus.NewRegistry()
	reg.MustRegister(exp)
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("Could not serve metrics", "err", err)
			os.Exit(1)
		}
	}()

	read := func() {
		names, bad, werr := nodeupdates.ReadWatched(watched)
		if len(bad) > 0 {
			slog.Warn("Left out watched entries that are not package names", "count", len(bad))
		}
		rctx, cancel := context.WithTimeout(ctx, readTimeout)
		defer cancel()
		k, kerr := nodeupdates.ReadKernel("/proc")
		if kerr != nil {
			slog.Warn("Could not read the running kernel, reboot need is unknown", "err", kerr)
		}
		r := nodeupdates.Collect(rctx, hostRoot, imageStatus, k, names, nodeupdates.AptGet)
		if werr != nil {
			// A watched package with no series reads as "not installed": fail instead.
			r.Err = errors.Join(r.Err, werr)
		}
		if r.Err != nil {
			slog.Error("Could not read pending updates", "err", r.Err)
		} else {
			slog.Info("Read pending updates", "pending", len(r.Pending), "held", len(r.Held))
		}
		exp.Set(r)
	}

	read()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = srv.Shutdown(sctx)
			cancel()
			return
		case <-t.C:
			read()
		}
	}
}
