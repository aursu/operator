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
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

// The restart phase says Applying once servers restart (fork note 51).

// A round of in-place patches that starts from Blocked and meets a conflict
// on one pod: the other pods are patched, so the phase is Applying. Before,
// the conflict returned before the status write, and the phase stayed
// Blocked while servers restarted on the new image.
func TestConflictInARoundWritesApplying(t *testing.T) {
	for _, broken := range []bool{false, true} {
		name := "the round after a hold"
		if broken {
			name = "the round for a pod that cannot start"
		}
		t.Run(name, func(t *testing.T) {
			old := inPlaceTemplate("minio:v1", "sidecar:v1")
			want := inPlaceTemplate("minio:v2", "sidecar:v1")
			b, pods := inPlaceBench(t, old, want, 3)
			b.tenant.Status.Restart = &miniov2.RestartStatus{Target: benchTarget(t, want), Phase: miniov2.RestartPhaseBlocked, BlockedBy: []string{"TenantNotHealthy"}}
			if broken {
				b.tenant.Status.HealthStatus = miniov2.HealthStatusYellow
				pods[2].Status.Conditions[0].Status = corev1.ConditionFalse
				pods[2].Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
				b.addPods(pods[2])
			}
			b.kube.PrependReactor("update", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
				if action.(k8stesting.UpdateActionImpl).GetObject().(*corev1.Pod).Name == "t1-pool-0-0" {
					return true, nil, k8serrors.NewConflict(schema.GroupResource{Resource: "pods"}, "t1-pool-0-0", errors.New("the object has been modified"))
				}
				return false, nil, nil
			})
			b.sync(want)
			for _, name := range []string{"t1-pool-0-1", "t1-pool-0-2"} {
				pod, err := b.kube.CoreV1().Pods("ns").Get(context.Background(), name, metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if image := pod.Spec.Containers[0].Image; image != "minio:v2" {
					t.Fatalf("pod %s runs %s, want minio:v2: the round did not patch the others", name, image)
				}
			}
			if b.phase() != miniov2.RestartPhaseApplying || len(b.tenant.Status.Restart.BlockedBy) != 0 {
				t.Errorf("phase %q, blocked by %v: want Applying, nothing", b.phase(), b.tenant.Status.Restart.BlockedBy)
			}
		})
	}
}

// The templates written for a ServersImage or Servers change while a pod
// cannot start and the tenant is not healthy: the next sync restarts every
// server whatever the health says, so the phase is not Blocked by
// TenantNotHealthy. Before, it was for a sync, right after RestartStarted.
func TestBrokenPodWriteIsNotHeldByHealth(t *testing.T) {
	old := benchTemplate("minio:v1", "/tmp/a")
	fixed := benchTemplate("minio:v1", "/tmp/b")
	ss := benchLive(t, old, 4)
	pods := []*corev1.Pod{
		benchPod(ss, "t1-pool-0-0", "node-a", "rev1", true),
		benchPod(ss, "t1-pool-0-1", "node-b", "rev1", true),
		benchPod(ss, "t1-pool-0-2", "node-c", "rev1", true),
		benchPod(ss, "t1-pool-0-3", "node-d", "rev1", false),
	}
	pods[3].Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "minio", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}}
	objs := []runtime.Object{ss, benchRevision(t, ss, "rev1", old), benchRevision(t, ss, "rev2", fixed)}
	for _, p := range pods {
		objs = append(objs, p)
	}
	b := newRestartBench(t, miniov2.HealthStatusYellow, objs...)
	b.addPods(pods...)
	b.sync(fixed) // the configuration check (fork note 54)
	b.sync(fixed)
	if !b.templateWritten() {
		t.Fatal("the templates are not written")
	}
	if b.phase() != miniov2.RestartPhaseApplying || len(b.tenant.Status.Restart.BlockedBy) != 0 {
		t.Errorf("phase %q, blocked by %v right after the write: want Applying, nothing", b.phase(), b.tenant.Status.Restart.BlockedBy)
	}
}

// A Template change with a broken pod on a tenant that is not healthy: the
// template is written for the broken pod (note 39), and the restart of the
// others still waits for the tenant's health, so the phase says so.
func TestTemplateWriteWithBrokenPodStaysHeld(t *testing.T) {
	old := benchTemplate("minio:v1", "/tmp/a")
	probed := benchTemplate("minio:v1", "/tmp/a")
	probed.Spec.Containers[0].LivenessProbe = &corev1.Probe{PeriodSeconds: 30}
	ss := benchLive(t, old, 3)
	pods := []*corev1.Pod{
		benchPod(ss, "t1-pool-0-0", "node-a", "rev1", true),
		benchPod(ss, "t1-pool-0-1", "node-b", "rev1", true),
		benchPod(ss, "t1-pool-0-2", "node-c", "rev1", false),
	}
	pods[2].Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "minio", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}}
	b := newRestartBench(t, miniov2.HealthStatusYellow, ss, benchRevision(t, ss, "rev1", old), benchRevision(t, ss, "rev2", probed), pods[0], pods[1], pods[2])
	b.addPods(pods...)
	b.sync(probed)
	if !b.templateWritten() {
		t.Fatal("the template is not written")
	}
	if b.phase() != miniov2.RestartPhaseBlocked {
		t.Errorf("phase %q right after the write, want Blocked: the others wait for a healthy tenant", b.phase())
	}
}
