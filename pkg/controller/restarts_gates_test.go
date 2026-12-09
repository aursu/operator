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

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	appslisters "k8s.io/client-go/listers/apps/v1"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
)

// The gates of a restart, after review 03 (fork note 39).

func (b *restartBench) patchedPods() []string {
	var names []string
	for _, a := range b.kube.Actions() {
		if pa, ok := a.(k8stesting.PatchActionImpl); ok && a.GetResource().Resource == "pods" {
			names = append(names, pa.GetName()+" "+string(pa.GetPatch()))
		}
	}
	return names
}

// a Sidecar change on pods that cannot be patched (images rewritten on
// create). Pod 0 is deleted instead; its replacement is Ready; pod 1 is
// deleted in the next sync with no look at the servers' drives. In this
// bench a StorageInfo call cannot succeed (no credentials, no server), so a
// build that asked the servers would not delete pod 1.
func TestSidecarAfterFallbackWaitsForDrives(t *testing.T) {
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v1", "sidecar:v2")
	b, pods := inPlaceBench(t, old, want, 3)
	for _, p := range pods {
		p.Spec.Containers[1].Image = "mirror.example/sidecar:v1"
		b.addPods(p)
	}
	b.start(want)
	b.sync(want)
	if got := b.deleted(); len(got) != 1 || got[0] != "t1-pool-0-0" {
		t.Fatalf("deleted %v, want t1-pool-0-0 (fallback)", got)
	}
	if b.tenant.Status.CurrentState != StatusUpdatingPods {
		t.Logf("state %q", b.tenant.Status.CurrentState)
	}
	// the informer sees pod 0 go; the StatefulSet re-creates it from rev2;
	// its MinIO restarted, and the pod is Ready
	b.c.observePodDeletion(pods[0])
	live, err := b.kube.AppsV1().StatefulSets("ns").Get(context.Background(), benchSS, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	np := benchPod(live, "t1-pool-0-0", "node-a", "rev2", true)
	np.UID = "uid-recreated"
	np.Spec.Containers = []corev1.Container{{Name: "minio", Image: "minio:v1"}, {Name: "sidecar", Image: "mirror.example/sidecar:v2"}}
	if err := b.c.podInformer.GetIndexer().Update(np); err != nil {
		t.Fatal(err)
	}
	b.sync(want)
	if got := b.deleted(); len(got) != 0 {
		t.Errorf("deleted %v right after pod 0 came back Ready: no check that every server sees every drive (message %q, state %q)",
			got, b.tenant.Status.Restart.Message, b.tenant.Status.CurrentState)
	}
}

// a Servers change, one pod broken, pools OrderedReady with a probe.
// The restart is held (existing test), but the first sync has already
// written the template: "Nothing is written while a precondition holds".
func TestBrokenPodNoWriteWhileOrderedReadyHolds(t *testing.T) {
	old := benchTemplate("minio:v1", "/tmp/a")
	old.Spec.Containers[0].ReadinessProbe = &corev1.Probe{PeriodSeconds: 5}
	fixed := benchTemplate("minio:v1", "/tmp/b")
	fixed.Spec.Containers[0].ReadinessProbe = &corev1.Probe{PeriodSeconds: 5}
	ss := benchLive(t, old, 2)
	ss.Spec.PodManagementPolicy = appsv1.OrderedReadyPodManagement
	pods := []*corev1.Pod{
		benchPod(ss, "t1-pool-0-0", "node-a", "rev1", true),
		benchPod(ss, "t1-pool-0-1", "node-b", "rev1", false),
	}
	pods[1].Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "minio", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}}
	b := newRestartBench(t, miniov2.HealthStatusYellow, ss, benchRevision(t, ss, "rev1", old), benchRevision(t, ss, "rev2", fixed), pods[0], pods[1])
	b.addPods(pods...)
	b.sync(fixed)
	if b.templateWritten() {
		t.Errorf("the template was written although OrderedReadyWithProbe holds the restart (phase %q, blockedBy %v)",
			b.phase(), b.tenant.Status.Restart.BlockedBy)
	}
	b.sync(fixed)
	if got := b.deleted(); len(got) != 0 || b.phase() != miniov2.RestartPhaseBlocked {
		t.Errorf("deleted %v, phase %q: want nothing deleted, Blocked", got, b.phase())
	}
}

// the same with KES not ready (its StatefulSet is not there).
func TestBrokenPodNoWriteWhileKESHolds(t *testing.T) {
	old := benchTemplate("minio:v1", "/tmp/a")
	fixed := benchTemplate("minio:v1", "/tmp/b")
	ss := benchLive(t, old, 2)
	pods := []*corev1.Pod{
		benchPod(ss, "t1-pool-0-0", "node-a", "rev1", true),
		benchPod(ss, "t1-pool-0-1", "node-b", "rev1", false),
	}
	pods[1].Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "minio", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}}
	b := newRestartBench(t, miniov2.HealthStatusYellow, ss, benchRevision(t, ss, "rev1", old), benchRevision(t, ss, "rev2", fixed), pods[0], pods[1])
	b.addPods(pods...)
	b.tenant.Spec.KES = &miniov2.KESConfig{}
	b.c.statefulSetLister = appslisters.NewStatefulSetLister(cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc}))
	b.sync(fixed)
	if b.templateWritten() {
		t.Errorf("the template was written although KESNotReady holds the restart (phase %q, blockedBy %v)",
			b.phase(), b.tenant.Status.Restart.BlockedBy)
	}
	// the fake clientset gives the tenant back without its spec
	b.tenant.Spec.KES = &miniov2.KESConfig{}
	b.sync(fixed)
	if got := b.deleted(); len(got) != 0 || b.phase() != miniov2.RestartPhaseBlocked {
		t.Errorf("deleted %v, phase %q: want nothing deleted, Blocked", got, b.phase())
	}
}

// the broken-pods branch restarts every server without setting
// the tenant state.
func TestBrokenPodRestartSetsState(t *testing.T) {
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v2", "sidecar:v1")
	b, pods := inPlaceBench(t, old, want, 3)
	b.tenant.Status.HealthStatus = miniov2.HealthStatusYellow
	b.tenant.Status.CurrentState = StatusWaitingMinIOIsHealthy
	pods[2].Status.Conditions[0].Status = corev1.ConditionFalse
	pods[2].Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	b.addPods(pods[2])
	b.sync(want)
	if got := b.updatedPods(); len(got) != 3 {
		t.Fatalf("updated %d pods, want 3", len(got))
	}
	if b.tenant.Status.CurrentState != StatusRestartingPods {
		t.Errorf("state %q while every server restarts, want %q", b.tenant.Status.CurrentState, StatusRestartingPods)
	}
}

// a change A -> B was written and held; the Tenant goes
// back to A and A is written again. The pods never left rev1 (A). Until the
// StatefulSet controller has seen the write, status.updateRevision still
// names rev2 (B). relabelPods runs before the observedGeneration check and
// stamps rev2 on pods that run A; the next sync then takes them for
// outdated and restarts every server.
func TestRelabelWaitsForUpdateRevision(t *testing.T) {
	a := benchTemplate("minio:v1", "/tmp/a")
	bb := benchTemplate("minio:v1", "/tmp/b")
	ss := benchLive(t, a, 3) // A written again, with A's target
	ss.Generation = 3
	ss.Status.ObservedGeneration = 2 // the controller has not seen it yet
	ss.Status.UpdateRevision = "rev2"
	pods := []*corev1.Pod{
		benchPod(ss, "t1-pool-0-0", "node-a", "rev1", true),
		benchPod(ss, "t1-pool-0-1", "node-b", "rev1", true),
		benchPod(ss, "t1-pool-0-2", "node-c", "rev1", true),
	}
	b := newRestartBench(t, miniov2.HealthStatusGreen, ss, benchRevision(t, ss, "rev1", a), benchRevision(t, ss, "rev2", bb), pods[0], pods[1], pods[2])
	b.addPods(pods...)
	b.sync(a)
	if got := b.patchedPods(); len(got) != 0 {
		t.Errorf("pods that run rev1 were relabelled with a stale update revision: %v", got)
	}

	// the consequence: the informer has the relabelled pods, the controller
	// has caught up (rev1 is the update revision again)
	b.observe(false)
	live, err := b.kube.AppsV1().StatefulSets("ns").Get(context.Background(), benchSS, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	live.Status.ObservedGeneration = 3
	live.Status.UpdateRevision = "rev1"
	if _, err := b.kube.AppsV1().StatefulSets("ns").UpdateStatus(context.Background(), live, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	b.sync(a)
	if got := b.deleted(); len(got) != 0 {
		t.Errorf("servers that already run the target were restarted: deleted %v, class %s", got, b.tenant.Status.Restart.Class)
	}
}

// A Metadata change patches no pod while the update revision does not record
// the target: the revision label would be stamped from it (fork note 39).
func TestMetadataWaitsForUpdateRevision(t *testing.T) {
	old := benchTemplate("minio:v1", "/tmp/a")
	want := benchTemplate("minio:v1", "/tmp/a")
	want.Annotations = map[string]string{"example.com/team": "storage"}
	ss := benchLive(t, want, 2)
	ss.Status.UpdateRevision = ""
	pods := []*corev1.Pod{
		benchPod(ss, "t1-pool-0-0", "node-a", "rev1", true),
		benchPod(ss, "t1-pool-0-1", "node-b", "rev1", true),
	}
	b := newRestartBench(t, miniov2.HealthStatusGreen, ss, benchRevision(t, ss, "rev1", old), pods[0], pods[1])
	b.addPods(pods...)
	b.start(want)
	b.sync(want)
	if got := b.patchedPods(); len(got) != 0 {
		t.Errorf("pods patched with an empty update revision: %v", got)
	}
}
