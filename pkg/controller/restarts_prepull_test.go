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
	"github.com/minio/operator/pkg/restarts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// Pre-pull pods and the opt-out (fork note 42).

func (b *restartBench) prePullPods(target string) int {
	b.t.Helper()
	set := labels.Set{prePullLabel: "t1"}
	if target != "" {
		set[miniov2.RestartTargetAnnotation] = target
	}
	list, err := b.kube.CoreV1().Pods("ns").List(context.Background(), metav1.ListOptions{LabelSelector: set.String()})
	if err != nil {
		b.t.Fatal(err)
	}
	return len(list.Items)
}

func prePullBench(t *testing.T) (*restartBench, corev1.PodTemplateSpec) {
	t.Helper()
	old := benchTemplate("minio:v1", "/tmp/a")
	ss := benchLive(t, old, 2)
	ss.Status.UpdateRevision = "rev1"
	pods := []*corev1.Pod{
		benchPod(ss, "t1-pool-0-0", "node-a", "rev1", true),
		benchPod(ss, "t1-pool-0-1", "node-b", "rev1", true),
	}
	b := newRestartBench(t, miniov2.HealthStatusGreen, ss, benchRevision(t, ss, "rev1", old), pods[0], pods[1])
	b.addPods(pods...)
	deleteCollectionOfPods(b.kube)
	return b, old
}

// deleteCollectionOfPods makes the fake clientset carry out a DeleteCollection
// of pods by label selector, which its tracker does not do by itself.
func deleteCollectionOfPods(kube *fake.Clientset) {
	kube.PrependReactor("delete-collection", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		dc := action.(k8stesting.DeleteCollectionActionImpl)
		list, err := kube.Tracker().List(corev1.SchemeGroupVersion.WithResource("pods"), corev1.SchemeGroupVersion.WithKind("Pod"), dc.GetNamespace())
		if err != nil {
			return true, nil, err
		}
		selector := dc.GetListRestrictions().Labels
		for _, item := range list.(*corev1.PodList).Items {
			if selector.Matches(labels.Set(item.Labels)) {
				if err := kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), item.Namespace, item.Name); err != nil {
					return true, nil, err
				}
			}
		}
		return true, nil, nil
	})
}

// A pre-pull that ends without writing the templates leaves no pod behind:
// held (Blocked), then replaced by another change; or the Tenant back on
// what the pods run.
func TestPrePullPodsGoWhenThePrePullEnds(t *testing.T) {
	t.Run("blocked, then another target", func(t *testing.T) {
		b, _ := prePullBench(t)
		want1 := benchTemplate("minio:v2", "/tmp/a")
		want2 := benchTemplate("minio:v3", "/tmp/a")
		b.sync(want1)
		target1 := b.tenant.Status.Restart.Target
		if b.phase() != miniov2.RestartPhasePrePulling || b.prePullPods(target1) != 2 {
			t.Fatalf("phase %q, %d pre-pull pods: want PrePulling, 2", b.phase(), b.prePullPods(target1))
		}
		b.tenant.Status.HealthStatus = miniov2.HealthStatusYellow
		b.sync(want1)
		if b.phase() != miniov2.RestartPhaseBlocked {
			t.Fatalf("phase %q, want Blocked", b.phase())
		}
		if n := b.prePullPods(""); n != 0 {
			t.Errorf("%d pre-pull pods left while the restart is held", n)
		}
		b.sync(want2)
		b.tenant.Status.HealthStatus = miniov2.HealthStatusGreen
		b.sync(want2)
		if n := b.prePullPods(target1); n != 0 {
			t.Errorf("%d pre-pull pods of the replaced target left", n)
		}
	})
	t.Run("back to what the pods run", func(t *testing.T) {
		b, old := prePullBench(t)
		b.sync(benchTemplate("minio:v2", "/tmp/a"))
		if b.prePullPods("") != 2 {
			t.Fatalf("%d pre-pull pods, want 2", b.prePullPods(""))
		}
		b.sync(old)
		if n := b.prePullPods(""); n != 0 {
			t.Errorf("%d pre-pull pods left after the Tenant went back (phase %q)", n, b.phase())
		}
	})
}

// The pre-pull pod on a node takes the security context, runtime class and
// priority class of the pool whose pod runs there, not the first pool's.
func TestPrePullPodTemplateOfTheNodesPool(t *testing.T) {
	pool0 := restartSS("t1-pool-0", "minio:v2")
	pool0.UID = "uid-ss-0"
	pool1 := restartSS("t1-pool-1", "minio:v2")
	pool1.UID = "uid-ss-1"
	gvisor := "gvisor"
	pool1.Spec.Template.Spec.RuntimeClassName = &gvisor
	pool1.Spec.Template.Spec.PriorityClassName = "storage"
	uid := int64(1234)
	pool1.Spec.Template.Spec.Containers[0].SecurityContext = &corev1.SecurityContext{RunAsUser: &uid}
	old := restartTemplate("minio:v1")
	pod := func(name, node string, ss *appsv1.StatefulSet) *corev1.Pod {
		p := readyPod(name, node)
		p.Namespace = "ns"
		p.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(ss, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))}
		return p
	}
	view := &restartView{
		desired: map[string]*appsv1.StatefulSet{pool0.Name: pool0, pool1.Name: pool1},
		live:    map[string]*appsv1.StatefulSet{pool0.Name: pool0, pool1.Name: pool1},
		states: []restarts.PodState{
			{Pod: pod("t1-pool-0-0", "node-a", pool0), Class: restarts.ClassServersImage, Template: &old},
			{Pod: pod("t1-pool-1-0", "node-b", pool1), Class: restarts.ClassServersImage, Template: &old},
		},
	}
	tmpl := nodeTemplate(view, "node-b")
	got := prePullPod(&miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns"}}, tmpl, "0123456789abcdef", []prePullImage{minioPrePull("minio:v2")}, "node-b")
	if got.Spec.RuntimeClassName == nil || *got.Spec.RuntimeClassName != gvisor || got.Spec.PriorityClassName != "storage" {
		t.Errorf("runtime class %v, priority class %q: want pool-1's", got.Spec.RuntimeClassName, got.Spec.PriorityClassName)
	}
	if sc := got.Spec.Containers[0].SecurityContext; sc == nil || sc.RunAsUser == nil || *sc.RunAsUser != uid {
		t.Errorf("security context %+v: want pool-1's", sc)
	}
	if nodeTemplate(view, "node-a") != &pool0.Spec.Template {
		t.Error("node-a does not get pool-0's template")
	}
}

// Moving to v1.min.io/restarts: statefulset clears status.restart and the
// pre-pull pods.
func TestClearRestartStatus(t *testing.T) {
	b, _ := prePullBench(t)
	b.sync(benchTemplate("minio:v2", "/tmp/a"))
	if b.tenant.Status.Restart == nil || b.prePullPods("") == 0 {
		t.Fatalf("restart %+v, %d pre-pull pods: want a pre-pull going on", b.tenant.Status.Restart, b.prePullPods(""))
	}
	tenant, err := b.c.clearRestartStatus(context.Background(), b.tenant)
	if err != nil {
		t.Fatal(err)
	}
	if tenant.Status.Restart != nil || b.prePullPods("") != 0 {
		t.Errorf("restart %+v, %d pre-pull pods: want both gone", tenant.Status.Restart, b.prePullPods(""))
	}
}
