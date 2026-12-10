// This file is part of MinIO Operator
// Copyright (c) 2026 MinIO, Inc.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <http://www.gnu.org/licenses/>.

package controller

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	appslisters "k8s.io/client-go/listers/apps/v1"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
)

// The cached ControllerRevisions and dry runs (fork note 45).

func countActions(kube *fake.Clientset, verb, resource string) int {
	n := 0
	for _, a := range kube.Actions() {
		if a.GetVerb() == verb && a.GetResource().Resource == resource {
			n++
		}
	}
	return n
}

// The revisions come from the cache when it has every one needed, and from
// the API when one is missing (a cache behind would make a pod's revision
// unknown: class Servers, every server restarted).
func TestPoolRevisionsFromCache(t *testing.T) {
	ss := restartSS("t1-pool-0", "minio:v1")
	ss.UID = "uid-ss"
	ss.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"v1.min.io/tenant": "t1"}}
	rev1 := revisionOf(t, ss, "rev1", "t1-config-a")
	rev2 := revisionOf(t, ss, "rev2", "t1-config-b")
	kube := fake.NewSimpleClientset(rev1, rev2)
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	if err := indexer.Add(rev1); err != nil {
		t.Fatal(err)
	}
	c := &Controller{kubeClientSet: kube, revisionLister: appslisters.NewControllerRevisionLister(indexer)}

	revisions, err := c.poolRevisions(context.Background(), ss, []string{"rev1"})
	if err != nil || revisions["rev1"] == nil || countActions(kube, "list", "controllerrevisions") != 0 {
		t.Errorf("rev1 cached: %v, %v, %d API lists; want it from the cache", revisions, err, countActions(kube, "list", "controllerrevisions"))
	}
	revisions, err = c.poolRevisions(context.Background(), ss, []string{"rev1", "rev2"})
	if err != nil || revisions["rev2"] == nil || countActions(kube, "list", "controllerrevisions") != 1 {
		t.Errorf("rev2 not cached yet: %v, %v, %d API lists; want it from the API", revisions, err, countActions(kube, "list", "controllerrevisions"))
	}
}

// One dry run per StatefulSet while its resourceVersion and the candidate
// stay the same; a new resourceVersion, another candidate or the ttl gives a
// new one.
func TestDesiredStatefulSetCached(t *testing.T) {
	ss := restartSS("t1-pool-0", "minio:v1")
	ss.ResourceVersion = "10"
	kube := fake.NewSimpleClientset(ss.DeepCopy())
	kube.PrependReactor("update", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, action.(k8stesting.UpdateActionImpl).GetObject(), nil
	})
	c := &Controller{kubeClientSet: kube, dryRuns: newDryRunCache()}
	dryRuns := func() int { return countActions(kube, "update", "statefulsets") }

	for i := 0; i < 3; i++ {
		if _, err := c.desiredStatefulSet(context.Background(), ss.DeepCopy()); err != nil {
			t.Fatal(err)
		}
	}
	if dryRuns() != 1 {
		t.Errorf("%d dry runs for an unchanged StatefulSet, want 1", dryRuns())
	}
	changed := ss.DeepCopy()
	changed.ResourceVersion = "11"
	if _, err := c.desiredStatefulSet(context.Background(), changed); err != nil {
		t.Fatal(err)
	}
	other := ss.DeepCopy()
	other.Spec.Template.Spec.Containers[0].Image = "minio:v2"
	if _, err := c.desiredStatefulSet(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if dryRuns() != 3 {
		t.Errorf("%d dry runs after a new resourceVersion and another candidate, want 3", dryRuns())
	}
	// the result handed out is a copy: changing it changes no cached entry
	got, err := c.desiredStatefulSet(context.Background(), other)
	if err != nil {
		t.Fatal(err)
	}
	got.Spec.Template.Spec.Containers[0].Image = "changed"
	again, _ := c.desiredStatefulSet(context.Background(), other)
	if again.Spec.Template.Spec.Containers[0].Image != "minio:v2" {
		t.Error("the cached result was changed through the copy handed out")
	}
	// after the ttl the dry run is made again
	entry := c.dryRuns.entries["ns/t1-pool-0"]
	entry.at = time.Now().Add(-2 * dryRunTTL)
	c.dryRuns.entries["ns/t1-pool-0"] = entry
	before := dryRuns()
	if _, err := c.desiredStatefulSet(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if dryRuns() != before+1 {
		t.Error("no new dry run after the ttl")
	}
}

// Entries past the ttl go with the next put: the entry of a StatefulSet that
// is gone does not stay for the life of the Operator (fork note 53). An entry
// within the ttl stays.
func TestDryRunCacheDropsEntriesPastTheTTL(t *testing.T) {
	d := newDryRunCache()
	ss := restartSS("x", "minio:v1")
	now := time.Now()
	for _, name := range []string{"ns/gone-0", "ns/gone-1", "ns/gone-2"} {
		d.put(name, "k", ss, now.Add(-2*dryRunTTL))
	}
	d.put("ns/recent", "k", ss, now.Add(-dryRunTTL/2))
	d.put("ns/live", "k", ss, now)
	if len(d.entries) != 2 {
		t.Errorf("%d entries, want 2 (recent and live)", len(d.entries))
	}
	for _, name := range []string{"ns/recent", "ns/live"} {
		if d.get(name, "k", now) == nil {
			t.Errorf("entry %s within the ttl is gone", name)
		}
	}
}
