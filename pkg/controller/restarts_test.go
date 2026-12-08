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
	"errors"
	"reflect"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/restarts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func restartTemplate(image string) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"v1.min.io/tenant": "t1", "v1.min.io/pool": "pool-0"}},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "minio", Image: image, ImagePullPolicy: corev1.PullIfNotPresent},
				{Name: "sidecar", Image: "sidecar:v1"},
			},
			ImagePullSecrets: []corev1.LocalObjectReference{{Name: "pull"}},
			SecurityContext:  &corev1.PodSecurityContext{RunAsUser: new(int64)},
		},
	}
}

func restartSS(name, image string) *appsv1.StatefulSet {
	replicas := int32(2)
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", UID: "uid-" + "name"},
		Spec: appsv1.StatefulSetSpec{
			Replicas:    &replicas,
			ServiceName: "t1-hl",
			Template:    restartTemplate(image),
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{
				{ObjectMeta: metav1.ObjectMeta{Name: "data0"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "data1"}},
			},
		},
	}
}

func readyPod(name, node string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue},
		}},
	}
}

func TestCandidateStatefulSet(t *testing.T) {
	live := restartSS("t1-pool-0", "minio:v1")
	live.Spec.UpdateStrategy = appsv1.StatefulSetUpdateStrategy{Type: appsv1.RollingUpdateStatefulSetStrategyType}
	live.Spec.Template.Labels["v1.min.io/zone"] = "zone-0"
	live.ResourceVersion = "42"
	expected := restartSS("t1-pool-0", "minio:v2")
	expected.Spec.Replicas = nil

	c := candidateStatefulSet(live, expected)
	if c.Spec.UpdateStrategy.Type != appsv1.OnDeleteStatefulSetStrategyType {
		t.Errorf("strategy %s, want OnDelete", c.Spec.UpdateStrategy.Type)
	}
	if c.Spec.Template.Spec.Containers[0].Image != "minio:v2" {
		t.Errorf("template not taken from expected")
	}
	if c.Spec.Template.Labels["v1.min.io/zone"] != "zone-0" {
		t.Errorf("legacy zone label not carried over")
	}
	if c.ResourceVersion != "42" || c.Spec.Replicas == nil || *c.Spec.Replicas != 2 {
		t.Errorf("only the template and the strategy may change: %+v", c)
	}
	if live.Spec.Template.Spec.Containers[0].Image != "minio:v1" || expected.Spec.Template.Labels["v1.min.io/zone"] != "" {
		t.Errorf("inputs modified")
	}
}

func TestCheckPod(t *testing.T) {
	pod := checkPod(restartSS("t1-pool-0", "minio:v2"))
	if pod.Name != "t1-pool-0-restart-check" || pod.Namespace != "ns" {
		t.Errorf("name %s/%s", pod.Namespace, pod.Name)
	}
	if pod.Spec.Hostname != "t1-pool-0-0" || pod.Spec.Subdomain != "t1-hl" {
		t.Errorf("hostname %s.%s", pod.Spec.Hostname, pod.Spec.Subdomain)
	}
	claims := map[string]string{}
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			claims[v.Name] = v.PersistentVolumeClaim.ClaimName
		}
	}
	want := map[string]string{"data0": "data0-t1-pool-0-0", "data1": "data1-t1-pool-0-0"}
	if !reflect.DeepEqual(claims, want) {
		t.Errorf("claims %v, want %v", claims, want)
	}
}

func TestPrePullNeeded(t *testing.T) {
	newTemplate := restartTemplate("minio:v2")
	oldTemplate := restartTemplate("minio:v1")
	view := &restartView{
		desired: map[string]*appsv1.StatefulSet{"t1-pool-0": restartSS("t1-pool-0", "minio:v2")},
		states: []restarts.PodState{
			{Pod: readyPod("p0", "node-b"), Template: &oldTemplate, Class: restarts.ClassServersImage},
			{Pod: readyPod("p1", "node-a"), Template: &oldTemplate, Class: restarts.ClassServersImage},
			{Pod: readyPod("p2", "node-a"), Template: &oldTemplate, Class: restarts.ClassServersImage},
			{Pod: readyPod("p3", "node-c"), Template: &newTemplate, Class: restarts.ClassNone},
			{Pod: readyPod("p4", "node-d"), Template: &newTemplate, Class: restarts.ClassSidecar},
			{Pod: readyPod("p5", ""), Template: &oldTemplate, Class: restarts.ClassServersImage},
			{Pod: readyPod("p6", "node-e"), Template: nil, Class: restarts.ClassServers},
		},
	}
	image, nodes := prePullNeeded(view)
	if image != "minio:v2" || !reflect.DeepEqual(nodes, []string{"node-a", "node-b", "node-e"}) {
		t.Errorf("prePullNeeded() = %s %v", image, nodes)
	}

	never := restartSS("t1-pool-0", "minio:v2")
	never.Spec.Template.Spec.Containers[0].ImagePullPolicy = corev1.PullNever
	view.desired["t1-pool-0"] = never
	if _, nodes := prePullNeeded(view); len(nodes) != 0 {
		t.Errorf("pull policy Never: nodes %v", nodes)
	}
}

func TestPrePullPod(t *testing.T) {
	tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", UID: "tenant-uid"}}
	template := restartTemplate("minio:v2")
	template.Spec.Containers[0].SecurityContext = &corev1.SecurityContext{RunAsNonRoot: new(bool)}
	pod := prePullPod(tenant, &template, "0123456789abcdef", "minio:v2", "node-a", 3)

	if pod.Name != "t1-prepull-01234567-3" || pod.Spec.NodeName != "node-a" {
		t.Errorf("pod %s on %s", pod.Name, pod.Spec.NodeName)
	}
	if _, ok := pod.Labels[miniov2.TenantLabel]; ok {
		t.Errorf("a pre-pull pod must not carry the tenant label")
	}
	if pod.Labels[prePullLabel] != "t1" || pod.Labels[miniov2.RestartTargetAnnotation] != "0123456789abcdef" {
		t.Errorf("labels %v", pod.Labels)
	}
	if !metav1.IsControlledBy(pod, tenant) {
		t.Errorf("not owned by the tenant")
	}
	ctr := pod.Spec.Containers[0]
	if ctr.Image != "minio:v2" || pod.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("image %s, restart policy %s", ctr.Image, pod.Spec.RestartPolicy)
	}
	if ctr.SecurityContext == nil || ctr.SecurityContext.RunAsNonRoot == nil || pod.Spec.SecurityContext == nil {
		t.Errorf("security contexts not taken from the template")
	}
	if !reflect.DeepEqual(pod.Spec.ImagePullSecrets, template.Spec.ImagePullSecrets) {
		t.Errorf("pull secrets %v", pod.Spec.ImagePullSecrets)
	}
	if ctr.Resources.Limits.Memory().IsZero() || ctr.Resources.Requests.Cpu().IsZero() {
		t.Errorf("no resources: %v", ctr.Resources)
	}
}

func TestMetadataPatch(t *testing.T) {
	from := restartTemplate("minio:v1")
	from.Labels["old"] = "x"
	from.Annotations = map[string]string{"gone": "1", "kept": "1"}
	to := restartTemplate("minio:v1")
	to.Labels["new"] = "y"
	to.Annotations = map[string]string{"kept": "2"}

	raw, err := metadataPatch(&from, &to, "t1-pool-0-abc")
	if err != nil {
		t.Fatal(err)
	}
	var patch struct {
		Metadata struct {
			Labels      map[string]*string `json:"labels"`
			Annotations map[string]*string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(raw, &patch); err != nil {
		t.Fatal(err)
	}
	l, a := patch.Metadata.Labels, patch.Metadata.Annotations
	if _, ok := l["old"]; !ok || l["old"] != nil {
		t.Errorf("removed label not set to null: %s", raw)
	}
	if l["new"] == nil || *l["new"] != "y" || l["controller-revision-hash"] == nil || *l["controller-revision-hash"] != "t1-pool-0-abc" {
		t.Errorf("labels: %s", raw)
	}
	if _, ok := a["gone"]; !ok || a["gone"] != nil || a["kept"] == nil || *a["kept"] != "2" {
		t.Errorf("annotations: %s", raw)
	}
	if _, err := metadataPatch(nil, &to, "r"); err == nil {
		t.Error("no error for an unknown revision")
	}
}

func TestPodsReady(t *testing.T) {
	ss := restartSS("t1-pool-0", "minio:v1")
	pools := []restartPool{{live: ss}}
	notReady := readyPod("p1", "n")
	notReady.Status.Conditions[0].Status = corev1.ConditionFalse
	deleting := readyPod("p1", "n")
	deleting.DeletionTimestamp = &metav1.Time{}

	tests := []struct {
		name string
		pods []*corev1.Pod
		want bool
	}{
		{"all ready", []*corev1.Pod{readyPod("p0", "n"), readyPod("p1", "n")}, true},
		{"one missing", []*corev1.Pod{readyPod("p0", "n")}, false},
		{"one not ready", []*corev1.Pod{readyPod("p0", "n"), notReady}, false},
		{"one being deleted", []*corev1.Pod{readyPod("p0", "n"), deleting}, false},
	}
	for _, tt := range tests {
		view := &restartView{}
		for _, p := range tt.pods {
			view.states = append(view.states, restarts.PodState{Pod: p})
		}
		if got := podsReady(view, pools); got != tt.want {
			t.Errorf("%s: podsReady() = %v", tt.name, got)
		}
	}
}

func TestBrokenAndOutdated(t *testing.T) {
	states := []restarts.PodState{
		{Pod: readyPod("p0", "n"), Class: restarts.ClassNone, Unstartable: true},
		{Pod: readyPod("p1", "n"), Class: restarts.ClassTemplate, Unstartable: true},
		{Pod: readyPod("p2", "n"), Class: restarts.ClassTemplate},
		{Pod: readyPod("p3", "n"), Class: restarts.ClassNone},
	}
	names := func(ss []restarts.PodState) []string {
		var out []string
		for _, s := range ss {
			out = append(out, s.Pod.Name)
		}
		return out
	}
	if got := names(brokenPods(states)); !reflect.DeepEqual(got, []string{"p1"}) {
		t.Errorf("brokenPods() = %v", got)
	}
	if got := names(outdated(states)); !reflect.DeepEqual(got, []string{"p1", "p2"}) {
		t.Errorf("outdated() = %v", got)
	}
}

func TestBlockerList(t *testing.T) {
	names, message := blockerList(map[restarts.Blocker]string{
		restarts.BlockerTenantNotHealthy: "health is \"yellow\"",
		restarts.BlockerKESNotReady:      "StatefulSet t1-kes is not updated and Ready",
	})
	if !reflect.DeepEqual(names, []string{"KESNotReady", "TenantNotHealthy"}) {
		t.Errorf("names %v", names)
	}
	if message != "StatefulSet t1-kes is not updated and Ready; health is \"yellow\"" {
		t.Errorf("message %q", message)
	}
}

// TestDeleteRestartPodObservedFirst: the informer reports the pod gone
// before Delete returns, as for an unscheduled pod. The deletion must not
// stay expected until the ttl.
func TestDeleteRestartPodObservedFirst(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "t1-pool-0-0", Namespace: "ns", UID: "uid-a",
		Labels: map[string]string{miniov2.TenantLabel: "t1"},
	}}
	tests := []struct {
		name    string
		err     error
		wantErr bool
	}{
		{"deleted", nil, false},
		{"already gone", k8serrors.NewNotFound(corev1.Resource("pods"), pod.Name), false},
		{"another pod of that name", k8serrors.NewConflict(corev1.Resource("pods"), pod.Name, nil), false},
		{"failed", k8serrors.NewInternalError(errors.New("etcd")), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewSimpleClientset(pod.DeepCopy())
			c := &Controller{kubeClientSet: client, restartExpectations: restarts.NewExpectations(restarts.DefaultExpectationsTTL)}
			client.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
				if tt.err != nil {
					return true, nil, tt.err
				}
				c.observePodDeletion(pod)
				return false, nil, nil
			})
			err := c.deleteRestartPod(context.Background(), "ns/t1", pod)
			if (err != nil) != tt.wantErr {
				t.Fatalf("deleteRestartPod() error %v, want error %v", err, tt.wantErr)
			}
			if !c.restartExpectations.Satisfied("ns/t1") {
				t.Error("deletion still expected")
			}
		})
	}
}

// TestRestartPreconditionsDesiredProbe: a probe the change adds to an
// OrderedReady pool blocks before the template is written.
func TestRestartPreconditionsDesiredProbe(t *testing.T) {
	live := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "t1-pool-0", Namespace: "ns"},
		Spec: appsv1.StatefulSetSpec{
			PodManagementPolicy: appsv1.OrderedReadyPodManagement,
			Template:            restartTemplate("minio:v1"),
		},
	}
	desired := live.DeepCopy()
	desired.Spec.Template = restartTemplate("minio:v2")
	desired.Spec.Template.Spec.Containers[0].ReadinessProbe = &corev1.Probe{PeriodSeconds: 5}
	view := &restartView{
		class:   restarts.ClassServers,
		desired: map[string]*appsv1.StatefulSet{live.Name: desired},
	}
	tenant := &miniov2.Tenant{Status: miniov2.TenantStatus{HealthStatus: miniov2.HealthStatusGreen}}
	c := &Controller{}
	blockers := c.restartPreconditions(tenant, []restartPool{{live: live}}, view).Check()
	if _, ok := blockers[restarts.BlockerOrderedReadyWithProbe]; !ok || len(blockers) != 1 {
		t.Errorf("blockers %v, want only %s", blockers, restarts.BlockerOrderedReadyWithProbe)
	}
}
