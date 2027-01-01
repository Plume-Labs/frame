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

package updater

import (
	"context"
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
)

// ClusterActivity counts what the Updates screen counts (src/lib/updates.ts):
// jobs running, installs not finished, OSD replacements not finished, Ceph not
// healthy. The two
// have to agree, or the console would offer "Update" for a request the updater
// then refuses, or the other way round.
func ClusterActivity(c client.Reader) func(ctx context.Context) (Activity, error) {
	return func(ctx context.Context) (Activity, error) {
		var a Activity

		var jobs hearthrackv1beta1.HearthJobList
		if err := c.List(ctx, &jobs); err != nil {
			return a, err
		}
		for i := range jobs.Items {
			if jobRunning(&jobs.Items[i]) {
				a.RunningJobs++
			}
		}

		var installs hearthrackv1beta1.HearthInstallList
		if err := c.List(ctx, &installs); err != nil {
			return a, err
		}
		for i := range installs.Items {
			if p := installs.Items[i].Status.Phase; p != "Ready" && p != "Failed" {
				a.InstallsInProgress++
			}
		}

		var repl hearthrackv1beta1.HearthOSDReplacementList
		if err := c.List(ctx, &repl); err != nil {
			return a, err
		}
		for i := range repl.Items {
			switch repl.Items[i].Status.Phase {
			case "Succeeded", "Cancelled", "Failed":
			default:
				a.OSDReplacementsActive++
			}
		}
		var err error
		a.CephNotHealthy, err = cephNotHealthy(ctx, c)
		return a, err
	}
}

var cephClusterListGVK = schema.GroupVersionKind{Group: "ceph.rook.io", Version: "v1", Kind: "CephClusterList"}

// cephNotHealthy reads every CephCluster, in every namespace, unstructured (no
// rook types in this binary). "" when Ceph is not installed (CRD absent or no
// CephCluster) or every cluster says HEALTH_OK. A missing health, or a read
// the updater is not allowed (its rbac.yaml not applied), is a reason, so it
// refuses and Force lifts it. Any other error (timeout, 5xx, connection) is
// returned and retried, like the lists above.
func cephNotHealthy(ctx context.Context, c client.Reader) (string, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(cephClusterListGVK)
	if err := c.List(ctx, l); err != nil {
		switch {
		case meta.IsNoMatchError(err) || apierrors.IsNotFound(err):
			return "", nil
		case apierrors.IsForbidden(err):
			return fmt.Sprintf("health could not be read: %v", err), nil
		}
		return "", err
	}
	var bad []string
	for i := range l.Items {
		h, _, _ := unstructured.NestedString(l.Items[i].Object, "status", "ceph", "health")
		if h == "HEALTH_OK" {
			continue
		}
		if h == "" {
			h = "health unknown"
		}
		bad = append(bad, l.Items[i].GetNamespace()+"/"+l.Items[i].GetName()+": "+h)
	}
	sort.Strings(bad)
	return strings.Join(bad, ", "), nil
}

// jobRunning is a HearthJob whose Ready condition says it is running (the console counts the same).
func jobRunning(j *hearthrackv1beta1.HearthJob) bool {
	c := meta.FindStatusCondition(j.Status.Conditions, "Ready")
	return c != nil && c.Reason == "Running"
}
