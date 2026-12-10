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
	"encoding/json"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	miniofake "github.com/minio/operator/pkg/client/clientset/versioned/fake"
	"github.com/minio/operator/pkg/restarts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"
)

// A bench that drives syncRestarts over fake clients: one pool StatefulSet,
// its ControllerRevisions and pods. The first version of it was written to
// reproduce the findings of a review (fork note 30).

const benchSS = "t1-pool-0"

type restartBench struct {
	t        *testing.T
	c        *Controller
	kube     *fake.Clientset
	recorder *record.FakeRecorder
	tenant   *miniov2.Tenant
	// checkExit and checkMessage are what a configuration check pod ends
	// with (fork note 54): exit 0, valid, unless a test says otherwise.
	checkExit    int32
	checkMessage string
}

// benchTemplate is a pool template; env stands for its configuration.
func benchTemplate(image, env string) corev1.PodTemplateSpec {
	tmpl := restartTemplate(image)
	tmpl.Labels[miniov2.TenantLabel] = "t1"
	if env != "" {
		tmpl.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "MINIO_CONFIG_ENV_FILE", Value: env}}
	}
	return tmpl
}

func benchTarget(t *testing.T, tmpl corev1.PodTemplateSpec) string {
	t.Helper()
	target, err := restarts.TargetHash(map[string]*corev1.PodTemplateSpec{benchSS: &tmpl})
	if err != nil {
		t.Fatal(err)
	}
	return target
}

// benchLive is the pool StatefulSet as written for tmpl: OnDelete, with the
// target of tmpl.
func benchLive(t *testing.T, tmpl corev1.PodTemplateSpec, replicas int32) *appsv1.StatefulSet {
	ss := restartSS(benchSS, "x")
	ss.UID = "uid-ss"
	ss.Spec.Replicas = &replicas
	ss.Spec.Template = tmpl
	ss.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"v1.min.io/tenant": "t1", "v1.min.io/pool": "pool-0"}}
	ss.Spec.UpdateStrategy = appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType}
	ss.Spec.PodManagementPolicy = appsv1.ParallelPodManagement
	ss.Annotations = map[string]string{miniov2.RestartTargetAnnotation: benchTarget(t, tmpl)}
	return ss
}

func benchRevision(t *testing.T, ss *appsv1.StatefulSet, name string, tmpl corev1.PodTemplateSpec) *appsv1.ControllerRevision {
	t.Helper()
	raw, err := json.Marshal(map[string]interface{}{"spec": map[string]interface{}{"template": tmpl}})
	if err != nil {
		t.Fatal(err)
	}
	return &appsv1.ControllerRevision{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "ns", Labels: ss.Spec.Selector.MatchLabels,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(ss, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))},
		},
		Data: runtime.RawExtension{Raw: raw},
	}
}

func benchPod(ss *appsv1.StatefulSet, name, node, revision string, ready bool) *corev1.Pod {
	p := readyPod(name, node)
	p.Namespace = "ns"
	p.UID = types.UID("uid-" + name + "-" + revision)
	p.Labels = map[string]string{
		"v1.min.io/tenant": "t1", "v1.min.io/pool": "pool-0",
		appsv1.ControllerRevisionHashLabelKey: revision,
	}
	p.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(ss, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))}
	p.Status.Phase = corev1.PodRunning
	// created and started just now: not "unstartable"
	p.CreationTimestamp = metav1.Now()
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "minio", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}}}}
	if !ready {
		p.Status.Conditions[0].Status = corev1.ConditionFalse
	}
	return p
}

func newRestartBench(t *testing.T, health miniov2.HealthStatus, objs ...runtime.Object) *restartBench {
	t.Helper()
	tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", UID: "uid-t1"}}
	tenant.Status.HealthStatus = health
	kube := fake.NewSimpleClientset(objs...)
	// a dry run writes nothing
	kube.PrependReactor("update", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if ua, ok := action.(k8stesting.UpdateActionImpl); ok && len(ua.UpdateOptions.DryRun) > 0 {
			return true, ua.GetObject(), nil
		}
		return false, nil, nil
	})
	kube.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if ca, ok := action.(k8stesting.CreateActionImpl); ok && len(ca.CreateOptions.DryRun) > 0 {
			return true, ca.GetObject(), nil
		}
		return false, nil, nil
	})
	recorder := record.NewFakeRecorder(100)
	c := &Controller{
		kubeClientSet:       kube,
		minioClientSet:      miniofake.NewSimpleClientset(tenant.DeepCopy()),
		recorder:            recorder,
		podInformer:         newPodIndexer(),
		restartExpectations: restarts.NewExpectations(restarts.DefaultExpectationsTTL),
	}
	b := &restartBench{t: t, c: c, kube: kube, recorder: recorder, tenant: tenant}
	// the kubelet: a configuration check pod runs at once and ends
	kube.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if pod, ok := action.(k8stesting.CreateActionImpl).GetObject().(*corev1.Pod); ok && pod.Labels[configCheckLabel] != "" {
			endConfigCheck(pod, b.checkExit, b.checkMessage)
		}
		return false, nil, nil
	})
	return b
}

// endConfigCheck plays the kubelet for a configuration check pod: its minio
// container ended with exit and, as FallbackToLogsOnError does on an error,
// message.
func endConfigCheck(pod *corev1.Pod, exit int32, message string) {
	pod.Status.Phase = corev1.PodSucceeded
	if exit != 0 {
		pod.Status.Phase = corev1.PodFailed
	}
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:  miniov2.MinIOServerName,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exit, Message: message}},
	}}
}

func (b *restartBench) addPods(pods ...*corev1.Pod) {
	for _, p := range pods {
		if err := b.c.podInformer.GetIndexer().Add(p); err != nil {
			b.t.Fatal(err)
		}
	}
}

// sync runs syncRestarts with the live StatefulSet of the tracker and the
// template the Tenant asks for.
func (b *restartBench) sync(want corev1.PodTemplateSpec) {
	b.t.Helper()
	live, err := b.kube.AppsV1().StatefulSets("ns").Get(context.Background(), benchSS, metav1.GetOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	expected := live.DeepCopy()
	expected.Spec.Template = want
	b.kube.ClearActions()
	if _, err := b.c.syncRestarts(context.Background(), b.tenant, []restartPool{{pool: &miniov2.Pool{Name: "pool-0"}, expected: expected, live: live}}, nil, false); err != nil {
		b.t.Fatalf("syncRestarts: %v", err)
	}
}

func (b *restartBench) phase() miniov2.RestartPhase {
	if b.tenant.Status.Restart == nil {
		return ""
	}
	return b.tenant.Status.Restart.Phase
}

// deleted returns the pods deleted by the last sync.
func (b *restartBench) deleted() []string {
	var names []string
	for _, a := range b.kube.Actions() {
		if da, ok := a.(k8stesting.DeleteActionImpl); ok && a.GetResource().Resource == "pods" {
			names = append(names, da.GetName())
		}
	}
	return names
}

func (b *restartBench) templateWritten() bool {
	for _, a := range b.kube.Actions() {
		if ua, ok := a.(k8stesting.UpdateActionImpl); ok && a.GetResource().Resource == "statefulsets" && len(ua.UpdateOptions.DryRun) == 0 {
			return true
		}
	}
	return false
}

// A change of the class Servers on a tenant with a pod that cannot start:
// every outdated pod is replaced at once, not only the broken one, which on
// the new configuration could not join the others (fork note 30).
func TestServersChangeWithBrokenPod(t *testing.T) {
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

	b.sync(fixed)
	if b.phase() != miniov2.RestartPhaseValidating {
		t.Fatalf("phase %q, want Validating: the configuration check first (fork note 54)", b.phase())
	}
	b.sync(fixed)
	if !b.templateWritten() {
		t.Fatal("the template is not written although a pod cannot start")
	}
	b.sync(fixed)
	if got := b.deleted(); len(got) != 4 {
		t.Fatalf("deleted %v, want every outdated pod", got)
	}
	if b.phase() != miniov2.RestartPhaseApplying {
		t.Errorf("phase %q, want Applying", b.phase())
	}
	if !hasEvent(drain(b.recorder), "RestartServers") {
		t.Error("no RestartServers event")
	}
}

// The same change of a tenant whose pools are OrderedReady with a probe
// stays held: all at once would wait for the first pod for ever.
func TestServersChangeWithBrokenPodOrderedReady(t *testing.T) {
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
	b.sync(fixed)
	if got := b.deleted(); len(got) != 0 || b.phase() != miniov2.RestartPhaseBlocked {
		t.Errorf("deleted %v, phase %q: want nothing deleted, Blocked", got, b.phase())
	}
}

// Servers split between the old and the new configuration (a pod re-created
// while the restart was held) cannot form one cluster: the tenant's health
// does not hold back the restart of the others.
func TestServersChangeSplit(t *testing.T) {
	old := benchTemplate("minio:v1", "/tmp/a")
	fixed := benchTemplate("minio:v1", "/tmp/b")
	ss := benchLive(t, fixed, 4)
	pods := []*corev1.Pod{
		benchPod(ss, "t1-pool-0-0", "node-a", "rev1", true),
		benchPod(ss, "t1-pool-0-1", "node-b", "rev1", true),
		benchPod(ss, "t1-pool-0-2", "node-c", "rev1", true),
		benchPod(ss, "t1-pool-0-3", "node-d", "rev2", false),
	}
	ss.Status.UpdateRevision = "rev2"
	b := newRestartBench(t, miniov2.HealthStatusYellow, ss, benchRevision(t, ss, "rev1", old), benchRevision(t, ss, "rev2", fixed), pods[0], pods[1], pods[2], pods[3])
	b.addPods(pods...)
	b.tenant.Status.Restart = &miniov2.RestartStatus{Target: benchTarget(t, fixed), Phase: miniov2.RestartPhaseBlocked}
	b.sync(fixed)
	if got := b.deleted(); len(got) != 3 {
		t.Errorf("deleted %v, want the three servers on the old configuration", got)
	}
}

// A Template change (same binary and configuration) still waits for a
// healthy tenant; only the broken pod is replaced.
func TestTemplateChangeWithBrokenPod(t *testing.T) {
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
	b.sync(probed)
	if got := b.deleted(); len(got) != 1 || got[0] != "t1-pool-0-2" {
		t.Errorf("deleted %v, want only the broken pod", got)
	}
}
