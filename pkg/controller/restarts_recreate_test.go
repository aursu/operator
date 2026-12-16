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
	"strings"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// A pool StatefulSet re-created for a new podManagementPolicy in the same
// edit as a change of its template (fork notes 20, 58). The create path
// writes the new template at once; the pods, kept by the orphan deletion,
// are adopted a few seconds later. Until then syncRestarts must not decide
// anything: it saw no pods, recorded the target as "no pod needs a
// restart", and the next sync deleted every pod without the pre-pull and
// the configuration check (issue #74).

// recreatedPool is the state right after the re-creation: the new
// StatefulSet with the template the Tenant asks for, no target annotation
// (the create path sets none), the old revision and pods not adopted yet.
// owner is the pods' controller: nil, or the deleted StatefulSet.
func recreatedPool(t *testing.T, old, want corev1.PodTemplateSpec, owner *appsv1.StatefulSet) (*appsv1.StatefulSet, []runtime.Object, []*corev1.Pod) {
	t.Helper()
	ss := benchLive(t, want, 2)
	ss.Annotations = nil
	rev := benchRevision(t, ss, "rev1", old)
	pods := []*corev1.Pod{
		benchPod(ss, "t1-pool-0-0", "node-a", "rev1", true),
		benchPod(ss, "t1-pool-0-1", "node-b", "rev1", true),
	}
	rev.OwnerReferences = nil
	for _, p := range pods {
		p.OwnerReferences = nil
		if owner != nil {
			p.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(owner, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))}
		}
	}
	objs := []runtime.Object{ss, rev}
	for _, p := range pods {
		objs = append(objs, p)
	}
	return ss, objs, pods
}

// adopt plays the StatefulSet controller: the revision and the pods get ss
// as their controller.
func (b *restartBench) adopt(ss *appsv1.StatefulSet, pods []*corev1.Pod) {
	b.t.Helper()
	ref := *metav1.NewControllerRef(ss, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))
	rev, err := b.kube.AppsV1().ControllerRevisions("ns").Get(b.t.Context(), "rev1", metav1.GetOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	rev.OwnerReferences = []metav1.OwnerReference{ref}
	if _, err := b.kube.AppsV1().ControllerRevisions("ns").Update(b.t.Context(), rev, metav1.UpdateOptions{}); err != nil {
		b.t.Fatal(err)
	}
	for _, p := range pods {
		p.OwnerReferences = []metav1.OwnerReference{ref}
		if err := b.c.podInformer.GetIndexer().Update(p); err != nil {
			b.t.Fatal(err)
		}
	}
}

// nothingDone fails when the last sync sent anything to the API or emitted
// an event.
func (b *restartBench) nothingDone(when string) {
	b.t.Helper()
	if acts := b.kube.Actions(); len(acts) > 0 {
		var verbs []string
		for _, a := range acts {
			verbs = append(verbs, a.GetVerb()+" "+a.GetResource().Resource)
		}
		b.t.Fatalf("%s: the sync acted (%s), want it to wait for the adoption", when, strings.Join(verbs, ", "))
	}
	if events := drain(b.recorder); len(events) > 0 {
		b.t.Fatalf("%s: events %v, want none", when, events)
	}
	if b.tenant.Status.Restart != nil {
		b.t.Fatalf("%s: restart status %+v, want none", when, b.tenant.Status.Restart)
	}
}

// The pods' controller while the adoption is pending: none (the garbage
// collector has removed the deleted StatefulSet's reference), or still the
// deleted StatefulSet. Both a change of the configuration (class Servers,
// the configuration check first) and of the image (the pre-pull first).
func TestRecreatedStatefulSetWaitsForAdoption(t *testing.T) {
	deleted := restartSS(benchSS, "minio:v1")
	deleted.UID = "uid-deleted"
	old := benchTemplate("minio:v1", "/tmp/a")
	for _, owner := range []struct {
		name string
		ss   *appsv1.StatefulSet
	}{{"no controller", nil}, {"deleted StatefulSet", deleted}} {
		t.Run(owner.name+", configuration change", func(t *testing.T) {
			want := benchTemplate("minio:v1", "/tmp/b")
			ss, objs, pods := recreatedPool(t, old, want, owner.ss)
			b := newRestartBench(t, miniov2.HealthStatusGreen, objs...)
			b.addPods(pods...)
			b.sync(want)
			b.nothingDone("before the adoption")
			b.sync(want)
			b.nothingDone("second sync before the adoption")

			b.adopt(ss, pods)
			b.sync(want)
			if b.phase() != miniov2.RestartPhaseValidating {
				t.Fatalf("phase %q after the adoption, want Validating: the configuration check first (fork note 54)", b.phase())
			}
			if got := b.deleted(); len(got) != 0 {
				t.Fatalf("deleted %v before the check", got)
			}
			b.sync(want)
			if !b.templateWritten() {
				t.Fatal("the target is not written after the check")
			}
			if hasEvent(drain(b.recorder), "RestartTargetRecorded") {
				t.Error("RestartTargetRecorded: the target was recorded as one that restarts no pod")
			}
			b.sync(want)
			if got := b.deleted(); len(got) != 2 {
				t.Fatalf("deleted %v, want every pod once the check passed", got)
			}
		})
		t.Run(owner.name+", image change", func(t *testing.T) {
			want := benchTemplate("minio:v2", "/tmp/a")
			ss, objs, pods := recreatedPool(t, old, want, owner.ss)
			b := newRestartBench(t, miniov2.HealthStatusGreen, objs...)
			b.addPods(pods...)
			b.sync(want)
			b.nothingDone("before the adoption")

			b.adopt(ss, pods)
			b.sync(want)
			if b.phase() != miniov2.RestartPhasePrePulling {
				t.Fatalf("phase %q after the adoption, want PrePulling", b.phase())
			}
			if !hasEvent(drain(b.recorder), "RestartPrePulling") {
				t.Error("no RestartPrePulling event")
			}
			if got := b.deleted(); len(got) != 0 || b.templateWritten() {
				t.Fatalf("deleted %v, template written %v: want neither before the pre-pull", got, b.templateWritten())
			}
		})
	}
}

// A re-creation for the policy alone (the template unchanged) restarts no
// pod once the pods are adopted, as before.
func TestRecreatedStatefulSetPolicyOnly(t *testing.T) {
	tmpl := benchTemplate("minio:v1", "/tmp/a")
	ss, objs, pods := recreatedPool(t, tmpl, tmpl, nil)
	b := newRestartBench(t, miniov2.HealthStatusGreen, objs...)
	b.addPods(pods...)
	b.sync(tmpl)
	b.nothingDone("before the adoption")

	b.adopt(ss, pods)
	b.sync(tmpl)
	if !hasEvent(drain(b.recorder), "RestartTargetRecorded") {
		t.Error("no RestartTargetRecorded event: the target of an unchanged template restarts no pod")
	}
	b.sync(tmpl)
	if got := b.deleted(); len(got) != 0 {
		t.Errorf("deleted %v, want none", got)
	}
}

// Pods the StatefulSet controller never adopts hold nothing: another
// controller's, one being deleted, one whose name is not <StatefulSet>-<n>.
func TestPodsNotAdoptedIgnores(t *testing.T) {
	tmpl := benchTemplate("minio:v1", "/tmp/a")
	ss := benchLive(t, tmpl, 2)
	pods := []*corev1.Pod{
		benchPod(ss, "t1-pool-0-0", "node-a", "rev1", true),
		benchPod(ss, "t1-pool-0-1", "node-b", "rev1", true),
	}
	other := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "rs", Namespace: "ns", UID: "uid-rs"}}
	foreign := benchPod(ss, "t1-pool-0-2", "node-c", "rev1", true)
	foreign.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(other, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))}
	terminating := benchPod(ss, "t1-pool-0-3", "node-d", "rev1", true)
	terminating.OwnerReferences = nil
	now := metav1.Now()
	terminating.DeletionTimestamp = &now
	stray := benchPod(ss, "t1-pool-0-debug", "node-e", "rev1", true)
	stray.OwnerReferences = nil
	otherPool := benchPod(ss, "t1-pool-1-0", "node-f", "rev1", true)
	otherPool.OwnerReferences = nil
	otherPool.Labels["v1.min.io/pool"] = "pool-1"

	b := newRestartBench(t, miniov2.HealthStatusGreen, ss)
	b.addPods(append(pods, foreign, terminating, stray, otherPool)...)
	if why := b.c.podsNotAdopted([]restartPool{{pool: &miniov2.Pool{Name: "pool-0"}, live: ss}}); why != "" {
		t.Errorf("podsNotAdopted: %q, want none", why)
	}

	orphan := benchPod(ss, "t1-pool-0-4", "node-g", "rev1", true)
	orphan.OwnerReferences = nil
	b.addPods(orphan)
	if why := b.c.podsNotAdopted([]restartPool{{pool: &miniov2.Pool{Name: "pool-0"}, live: ss}}); !strings.Contains(why, "t1-pool-0-4") {
		t.Errorf("podsNotAdopted: %q, want the orphan t1-pool-0-4", why)
	}
}

func TestStatefulSetMemberName(t *testing.T) {
	for name, want := range map[string]bool{
		"t1-pool-0-0":     true,
		"t1-pool-0-12":    true,
		"t1-pool-0-":      false,
		"t1-pool-0-x":     false,
		"t1-pool-0-1a":    false,
		"t1-pool-01-0":    false,
		"t1-pool-0":       false,
		"other-t1-pool-0": false,
	} {
		if got := statefulSetMemberName("t1-pool-0", name); got != want {
			t.Errorf("statefulSetMemberName(%q) = %v, want %v", name, got, want)
		}
	}
}
