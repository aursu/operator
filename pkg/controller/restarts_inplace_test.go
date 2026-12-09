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
	"errors"
	"strings"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	miniofake "github.com/minio/operator/pkg/client/clientset/versioned/fake"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

// In-place image patch through syncRestarts (fork note 32).

// inPlaceTemplate is a bench template whose images are never pulled, so
// that the restart goes without a pre-pull.
func inPlaceTemplate(minio, sidecar string) corev1.PodTemplateSpec {
	tmpl := benchTemplate(minio, "/tmp/a")
	tmpl.Spec.Containers[0].ImagePullPolicy = corev1.PullNever
	tmpl.Spec.Containers[1].Image = sidecar
	tmpl.Spec.Containers[1].ImagePullPolicy = corev1.PullNever
	return tmpl
}

// inPlaceBench is a pool of n pods on rev1 (old), whose StatefulSet already
// carries the template want and the update revision rev2 recording it.
func inPlaceBench(t *testing.T, old, want corev1.PodTemplateSpec, n int) (*restartBench, []*corev1.Pod) {
	t.Helper()
	ss := benchLive(t, want, int32(n))
	ss.Status.UpdateRevision = "rev2"
	objs := []runtime.Object{ss, benchRevision(t, ss, "rev1", old), benchRevision(t, ss, "rev2", want)}
	var pods []*corev1.Pod
	for i := 0; i < n; i++ {
		p := benchPod(ss, "t1-pool-0-"+string(rune('0'+i)), "node-"+string(rune('a'+i)), "rev1", true)
		p.Spec.Containers = []corev1.Container{
			{Name: "minio", Image: old.Spec.Containers[0].Image},
			{Name: "sidecar", Image: old.Spec.Containers[1].Image},
		}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{
			{Name: "minio", ContainerID: "containerd://minio-" + p.Name, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}}},
			{Name: "sidecar", ContainerID: "containerd://sidecar-" + p.Name, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}}},
		}
		pods = append(pods, p)
		objs = append(objs, p)
	}
	b := newRestartBench(t, miniov2.HealthStatusGreen, objs...)
	b.addPods(pods...)
	return b, pods
}

// updatedPods returns the pods updated by the last sync, by name.
func (b *restartBench) updatedPods() map[string]*corev1.Pod {
	out := map[string]*corev1.Pod{}
	for _, a := range b.kube.Actions() {
		if ua, ok := a.(k8stesting.UpdateActionImpl); ok && a.GetResource().Resource == "pods" {
			pod := ua.GetObject().(*corev1.Pod)
			out[pod.Name] = pod
		}
	}
	return out
}

// observe puts the pods of the tracker into the informer, with the
// containers restarted when restarted is set: what the kubelet does after
// a patch.
func (b *restartBench) observe(restarted bool) {
	b.t.Helper()
	list, err := b.kube.CoreV1().Pods("ns").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	for i := range list.Items {
		pod := list.Items[i].DeepCopy()
		if restarted {
			for j := range pod.Status.ContainerStatuses {
				pod.Status.ContainerStatuses[j].ContainerID += "-new"
			}
		}
		if err := b.c.podInformer.GetIndexer().Update(pod); err != nil {
			b.t.Fatal(err)
		}
	}
}

func (b *restartBench) start(want corev1.PodTemplateSpec) {
	b.t.Helper()
	b.tenant.Status.Restart = &miniov2.RestartStatus{Target: benchTarget(b.t, want), Phase: miniov2.RestartPhaseApplying}
}

// A new MinIO image: every pod patched in place at once, none deleted, and
// the restart Done only once the new containers run.
func TestServersImageInPlace(t *testing.T) {
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v2", "sidecar:v1")
	b, _ := inPlaceBench(t, old, want, 3)
	b.start(want)

	b.sync(want)
	if got := b.deleted(); len(got) != 0 {
		t.Fatalf("deleted %v, want every pod patched in place", got)
	}
	updated := b.updatedPods()
	if len(updated) != 3 {
		t.Fatalf("updated %d pods, want 3", len(updated))
	}
	for name, pod := range updated {
		if pod.Spec.Containers[0].Image != "minio:v2" || pod.Labels[appsv1.ControllerRevisionHashLabelKey] != "rev2" ||
			pod.Annotations[miniov2.RestartPatchedAnnotation] == "" {
			t.Errorf("pod %s: image %s, revision %s, record %q", name, pod.Spec.Containers[0].Image,
				pod.Labels[appsv1.ControllerRevisionHashLabelKey], pod.Annotations[miniov2.RestartPatchedAnnotation])
		}
	}
	if !hasEvent(drain(b.recorder), "RestartImagesPatched") {
		t.Error("no RestartImagesPatched event")
	}
	if b.tenant.Status.CurrentState != StatusRestartingPods {
		t.Errorf("state %q", b.tenant.Status.CurrentState)
	}

	// relabeled, but the kubelet has not restarted the containers yet
	b.observe(false)
	b.sync(want)
	if b.phase() != miniov2.RestartPhaseApplying || b.tenant.Status.Restart.PodsUpdated != 0 {
		t.Errorf("phase %q, %d pods updated: want Applying, 0 before the containers restart", b.phase(), b.tenant.Status.Restart.PodsUpdated)
	}
	if len(b.updatedPods()) != 0 || len(b.deleted()) != 0 {
		t.Errorf("pods touched again while the patch takes effect")
	}

	b.observe(true)
	b.sync(want)
	if b.phase() != miniov2.RestartPhaseDone || b.tenant.Status.Restart.PodsUpdated != 3 {
		t.Errorf("phase %q, %d pods updated: want Done, 3", b.phase(), b.tenant.Status.Restart.PodsUpdated)
	}
}

// A pod whose images were rewritten when it was created, or whose update a
// webhook refuses, is deleted instead; the others are still patched.
func TestServersImageFallback(t *testing.T) {
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v2", "sidecar:v1")
	for _, tt := range []struct {
		name  string
		setup func(*restartBench, []*corev1.Pod)
	}{
		{"images rewritten", func(b *restartBench, pods []*corev1.Pod) {
			pods[1].Spec.Containers[0].Image = "mirror.example/minio:v1"
			b.addPods(pods[1])
		}},
		{"update refused", func(b *restartBench, _ []*corev1.Pod) {
			b.kube.PrependReactor("update", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
				if action.(k8stesting.UpdateActionImpl).GetObject().(*corev1.Pod).Name == "t1-pool-0-1" {
					return true, nil, k8serrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "t1-pool-0-1", nil)
				}
				return false, nil, nil
			})
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, pods := inPlaceBench(t, old, want, 3)
			b.start(want)
			tt.setup(b, pods)
			b.sync(want)
			if got := b.deleted(); len(got) != 1 || got[0] != "t1-pool-0-1" {
				t.Errorf("deleted %v, want t1-pool-0-1", got)
			}
			updated := b.updatedPods()
			if updated["t1-pool-0-0"] == nil || updated["t1-pool-0-2"] == nil {
				t.Errorf("updated %d pods, want t1-pool-0-0 and t1-pool-0-2", len(updated))
			}
			if !hasEvent(drain(b.recorder), "RestartPatchFallback") {
				t.Error("no RestartPatchFallback event")
			}
		})
	}
}

// An update revision that does not record the target yet: nothing is
// patched, and nothing deleted (it would come back on the old revision).
func TestServersImageWaitsForUpdateRevision(t *testing.T) {
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v2", "sidecar:v1")
	b, _ := inPlaceBench(t, old, want, 2)
	live, err := b.kube.AppsV1().StatefulSets("ns").Get(context.Background(), benchSS, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	live.Status.UpdateRevision = "rev1"
	if _, err := b.kube.AppsV1().StatefulSets("ns").UpdateStatus(context.Background(), live, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	b.start(want)
	b.sync(want)
	if len(b.updatedPods()) != 0 || len(b.deleted()) != 0 {
		t.Errorf("updated %d, deleted %v: want nothing before the update revision records the target", len(b.updatedPods()), b.deleted())
	}
	if b.tenant.Status.Restart.Message == "" {
		t.Error("no message saying what the restart waits for")
	}
}

// An Operator upgrade: the sidecar image patched in place, one pod at a
// time, the next once the previous sidecar runs and every pod is Ready.
func TestSidecarInPlace(t *testing.T) {
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v1", "sidecar:v2")
	b, _ := inPlaceBench(t, old, want, 3)
	b.start(want)

	b.sync(want)
	updated := b.updatedPods()
	if len(updated) != 1 || updated["t1-pool-0-0"] == nil || len(b.deleted()) != 0 {
		t.Fatalf("updated %d pods, deleted %v: want only t1-pool-0-0 patched", len(updated), b.deleted())
	}
	pod := updated["t1-pool-0-0"]
	if pod.Spec.Containers[0].Image != "minio:v1" || pod.Spec.Containers[1].Image != "sidecar:v2" {
		t.Errorf("images %s, %s", pod.Spec.Containers[0].Image, pod.Spec.Containers[1].Image)
	}
	if !hasEvent(drain(b.recorder), "RestartSidecarPatched") {
		t.Error("no RestartSidecarPatched event")
	}
	if b.tenant.Status.CurrentState != StatusUpdatingPods {
		t.Errorf("state %q, want %q: MinIO does not restart", b.tenant.Status.CurrentState, StatusUpdatingPods)
	}

	b.observe(false)
	b.sync(want)
	if len(b.updatedPods()) != 0 {
		t.Error("the next pod was patched before the previous sidecar restarted")
	}

	b.observe(true)
	b.sync(want)
	if updated := b.updatedPods(); len(updated) != 1 || updated["t1-pool-0-1"] == nil {
		t.Errorf("updated %v, want t1-pool-0-1 next", updated)
	}
}

// A pod that crashes on the old image is repaired by the new one: on a
// yellow tenant every outdated pod is patched in place, none deleted.
func TestServersImageRepairsBrokenPod(t *testing.T) {
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v2", "sidecar:v1")
	b, pods := inPlaceBench(t, old, want, 3)
	b.tenant.Status.HealthStatus = miniov2.HealthStatusYellow
	pods[2].Status.Conditions[0].Status = corev1.ConditionFalse
	pods[2].Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	b.addPods(pods[2])

	b.sync(want)
	if got := b.deleted(); len(got) != 0 {
		t.Errorf("deleted %v, want every pod patched in place", got)
	}
	if got := b.updatedPods(); len(got) != 3 {
		t.Errorf("updated %d pods, want 3", len(got))
	}
}

// A conflict on one pod does not end the round: the other pods are patched
// in the same sync, the one with the conflict in the next (fork note 40).
func TestServersImageConflictDoesNotEndTheRound(t *testing.T) {
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v2", "sidecar:v1")
	b, _ := inPlaceBench(t, old, want, 3)
	b.start(want)
	b.kube.PrependReactor("update", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.(k8stesting.UpdateActionImpl).GetObject().(*corev1.Pod).Name == "t1-pool-0-0" {
			return true, nil, k8serrors.NewConflict(schema.GroupResource{Resource: "pods"}, "t1-pool-0-0", errors.New("the object has been modified"))
		}
		return false, nil, nil
	})
	b.sync(want)
	if updated := b.updatedPods(); updated["t1-pool-0-1"] == nil || updated["t1-pool-0-2"] == nil {
		t.Errorf("after a conflict on pod 0 the other pods were not patched: %d updated", len(updated))
	}
}

// A pod gone between the informer and the Update is not counted as patched.
func TestSidecarPodGoneIsNotPatched(t *testing.T) {
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v1", "sidecar:v2")
	b, _ := inPlaceBench(t, old, want, 3)
	b.start(want)
	b.kube.PrependReactor("update", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, k8serrors.NewNotFound(schema.GroupResource{Resource: "pods"}, "t1-pool-0-0")
	})
	b.sync(want)
	if events := drain(b.recorder); hasEvent(events, "RestartSidecarPatched") {
		t.Errorf("RestartSidecarPatched for a pod that is gone: %v", events)
	}
}

// When no pod could be patched (every one fell back to deletion), the round
// reports the deletion, not "0 of N patched".
func TestServersImageAllFallbackEvent(t *testing.T) {
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v2", "sidecar:v1")
	b, pods := inPlaceBench(t, old, want, 3)
	for _, p := range pods {
		p.Spec.Containers[0].Image = "mirror.example/minio:v1"
		b.addPods(p)
	}
	b.start(want)
	b.sync(want)
	if got := b.deleted(); len(got) != 3 {
		t.Fatalf("deleted %v, want all three", got)
	}
	events := drain(b.recorder)
	for _, e := range events {
		if strings.Contains(e, " RestartImagesPatched ") {
			t.Errorf("event for a round that patched nothing: %s", e)
		}
	}
	if !hasEvent(events, "RestartServers") {
		t.Errorf("no RestartServers event: %v", events)
	}
}

// conflictStatusWrites makes the next n status writes of the tenant fail with
// a conflict, as when the health check writes the status meanwhile; n < 0:
// every one.
func conflictStatusWrites(b *restartBench, n int) {
	b.c.minioClientSet.(*miniofake.Clientset).PrependReactor("update", "tenants", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "status" || n == 0 {
			return false, nil, nil
		}
		n--
		return true, nil, k8serrors.NewConflict(schema.GroupResource{Group: "minio.min.io", Resource: "tenants"}, "t1", errors.New("the object has been modified"))
	})
}

// patchedAndRestarted brings the bench to a restart whose pods all run the
// target: patched in place, containers restarted.
func patchedAndRestarted(t *testing.T) (*restartBench, corev1.PodTemplateSpec) {
	t.Helper()
	old := inPlaceTemplate("minio:v1", "sidecar:v1")
	want := inPlaceTemplate("minio:v2", "sidecar:v1")
	b, _ := inPlaceBench(t, old, want, 3)
	b.start(want)
	b.sync(want)
	b.observe(true)
	drain(b.recorder)
	return b, want
}

// The status write of Done wins over a few conflicts in a row (fork note 41).
func TestRestartDoneSurvivesConflicts(t *testing.T) {
	b, want := patchedAndRestarted(t)
	conflictStatusWrites(b, 3)
	b.sync(want)
	if b.phase() != miniov2.RestartPhaseDone {
		t.Errorf("phase %q after three conflicts, want Done", b.phase())
	}
	if events := drain(b.recorder); !hasEvent(events, "RestartDone") {
		t.Errorf("no RestartDone: %v", events)
	}
}

// RestartDone goes out only once the status says Done: a write that fails is
// retried by the next sync, which would emit it a second time.
func TestRestartDoneNotEmittedWhenWriteFails(t *testing.T) {
	b, want := patchedAndRestarted(t)
	conflictStatusWrites(b, -1)
	live, err := b.kube.AppsV1().StatefulSets("ns").Get(context.Background(), benchSS, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	expected := live.DeepCopy()
	expected.Spec.Template = want
	if _, err := b.c.syncRestarts(context.Background(), b.tenant, []restartPool{{pool: &miniov2.Pool{Name: "pool-0"}, expected: expected, live: live}}, nil, false); err == nil {
		t.Fatal("no error although every status write failed")
	}
	if events := drain(b.recorder); hasEvent(events, "RestartDone") {
		t.Errorf("RestartDone emitted although the status was not written: %v", events)
	}
}
