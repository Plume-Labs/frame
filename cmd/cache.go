package main

import (
	corev1 "k8s.io/api/core/v1"
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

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
