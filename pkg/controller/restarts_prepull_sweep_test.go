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
	miniofake "github.com/minio/operator/pkg/client/clientset/versioned/fake"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

// Pre-pull pods exist only while status.restart says PrePulling (fork note
// 49): they go before the status enters another phase or another target,
// also when the status never knew of them.

// syncErr is sync that returns the error of syncRestarts instead of failing.
func (b *restartBench) syncErr(want corev1.PodTemplateSpec) error {
	b.t.Helper()
	live, err := b.kube.AppsV1().StatefulSets("ns").Get(context.Background(), benchSS, metav1.GetOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	expected := live.DeepCopy()
	expected.Spec.Template = want
	b.kube.ClearActions()
	_, err = b.c.syncRestarts(context.Background(), b.tenant, []restartPool{{pool: &miniov2.Pool{Name: "pool-0"}, expected: expected, live: live}}, nil, false)
	return err
}

// prePullKubelet plays the kubelet for the pre-pull pods: one of an image in
// pullable has pulled and ended; any other waits in ImagePullBackOff, Pending.
func (b *restartBench) prePullKubelet(pullable string) {
	b.t.Helper()
	list, err := b.kube.CoreV1().Pods("ns").List(context.Background(), metav1.ListOptions{LabelSelector: prePullLabel + "=t1"})
	if err != nil {
		b.t.Fatal(err)
	}
	for i := range list.Items {
		p := list.Items[i].DeepCopy()
		if p.Labels[configCheckLabel] != "" {
			continue
		}
		if p.Spec.Containers[0].Image == pullable {
			p.Status.Phase = corev1.PodSucceeded
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "pull", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}}}
		} else {
			p.Status.Phase = corev1.PodPending
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "pull", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}
		}
		if _, err := b.kube.CoreV1().Pods("ns").UpdateStatus(context.Background(), p, metav1.UpdateOptions{}); err != nil {
			b.t.Fatal(err)
		}
	}
}

func TestPrePullPodsGoWhateverTheStatusKnew(t *testing.T) {
	// The restart is held while pre-pulling and the delete fails once: the
	// status stays PrePulling, so the next sync deletes and writes again.
	// Before, the status was written first and no later sync deleted.
	t.Run("a delete that fails", func(t *testing.T) {
		b, _ := prePullBench(t)
		want := benchTemplate("minio:v2", "/tmp/a")
		b.sync(want)
		if b.phase() != miniov2.RestartPhasePrePulling || b.prePullPods("") != 2 {
			t.Fatalf("phase %q, %d pre-pull pods: want PrePulling, 2", b.phase(), b.prePullPods(""))
		}
		failed := false
		b.kube.PrependReactor("delete-collection", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			if !failed {
				failed = true
				return true, nil, errors.New("the API server is away")
			}
			return false, nil, nil
		})
		b.tenant.Status.HealthStatus = miniov2.HealthStatusYellow
		if err := b.syncErr(want); err == nil {
			t.Fatal("the sync with the failing delete returned no error")
		}
		if b.phase() != miniov2.RestartPhasePrePulling {
			t.Errorf("phase %q after the failing delete, want PrePulling still", b.phase())
		}
		b.sync(want)
		if b.phase() != miniov2.RestartPhaseBlocked || b.prePullPods("") != 0 {
			t.Errorf("phase %q, %d pre-pull pods: want Blocked, 0", b.phase(), b.prePullPods(""))
		}
	})

	// The pods are created, the first write of PrePulling fails, and the
	// Tenant goes back to what the pods run: the status never said
	// PrePulling, and the pods still go.
	t.Run("the write of PrePulling fails", func(t *testing.T) {
		b, old := prePullBench(t)
		failed := false
		b.c.minioClientSet.(*miniofake.Clientset).PrependReactor("update", "tenants", func(k8stesting.Action) (bool, runtime.Object, error) {
			if !failed {
				failed = true
				return true, nil, errors.New("the API server is away")
			}
			return false, nil, nil
		})
		if err := b.syncErr(benchTemplate("minio:v2", "/tmp/a")); err == nil {
			t.Fatal("the sync with the failing status write returned no error")
		}
		if b.tenant.Status.Restart != nil || b.prePullPods("") != 2 {
			t.Fatalf("restart %+v, %d pre-pull pods: want none, 2", b.tenant.Status.Restart, b.prePullPods(""))
		}
		b.sync(old)
		if n := b.prePullPods(""); n != 0 {
			t.Errorf("%d pre-pull pods left after the Tenant went back (phase %q)", n, b.phase())
		}
	})

	// A pre-pull replaced by another: the old target's pods go, the new
	// target's pods stay. Before, the write of PrePulling for the new
	// target deleted the pods the same sync had created.
	t.Run("replaced by another pre-pull", func(t *testing.T) {
		b, _ := prePullBench(t)
		b.sync(benchTemplate("minio:v2", "/tmp/a"))
		target1 := b.tenant.Status.Restart.Target
		b.sync(benchTemplate("minio:v3", "/tmp/a"))
		target2 := b.tenant.Status.Restart.Target
		if target1 == target2 || b.phase() != miniov2.RestartPhasePrePulling {
			t.Fatalf("phase %q, target changed %v: want PrePulling for another target", b.phase(), target1 != target2)
		}
		if n1, n2 := b.prePullPods(target1), b.prePullPods(target2); n1 != 0 || n2 != 2 {
			t.Errorf("%d pods of the replaced target, %d of the new one: want 0, 2", n1, n2)
		}
	})

	// A quota with room for one pre-pull pod and an image that cannot be
	// pulled: the pod that got in waits in ImagePullBackOff and holds the
	// quota, and the status says Failed, never PrePulling. Before, nothing
	// deleted that pod, and the pre-pull of the corrected image was refused
	// on every retry.
	t.Run("refused part way by the quota", func(t *testing.T) {
		b, _ := prePullBench(t)
		bad := benchTemplate("minio:no-such-tag", "/tmp/a")
		good := benchTemplate("minio:v2", "/tmp/a")
		b.kube.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
			if len(action.(k8stesting.CreateActionImpl).CreateOptions.DryRun) > 0 {
				return false, nil, nil
			}
			list, err := b.kube.Tracker().List(corev1.SchemeGroupVersion.WithResource("pods"), corev1.SchemeGroupVersion.WithKind("Pod"), "ns")
			if err != nil {
				return true, nil, err
			}
			for _, p := range list.(*corev1.PodList).Items {
				if _, ok := p.Labels[prePullLabel]; ok && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
					return true, nil, k8serrors.NewForbidden(schema.GroupResource{Resource: "pods"}, p.Name,
						errors.New("exceeded quota: q, requested: requests.cpu=100m, used: requests.cpu=4100m, limited: requests.cpu=4100m"))
				}
			}
			return false, nil, nil
		})
		for i := 0; i < 3; i++ {
			if err := b.syncErr(bad); err != nil {
				t.Fatal(err)
			}
			b.prePullKubelet("minio:v2")
		}
		if b.phase() != miniov2.RestartPhaseFailed {
			t.Fatalf("phase %q with the bad image, want Failed", b.phase())
		}
		badTarget := b.tenant.Status.Restart.Target
		written := false
		for i := 0; i < 8 && !written; i++ {
			if err := b.syncErr(good); err != nil {
				t.Fatal(err)
			}
			written = b.templateWritten()
			b.prePullKubelet("minio:v2")
		}
		if !written {
			t.Errorf("after 8 syncs of the corrected image the restart is %q with %d pods of the bad image; want the templates written",
				b.phase(), b.prePullPods(badTarget))
		}
		if n := b.prePullPods(""); n != 0 {
			t.Errorf("%d pre-pull pods left after the templates were written", n)
		}
	})
}
