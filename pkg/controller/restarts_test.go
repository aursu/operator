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
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/restarts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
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
	// p6's revision is unknown: it is re-created, and needs both images
	images, nodes := prePullNeeded(view)
	if !reflect.DeepEqual(images, []prePullImage{minioPrePull("minio:v2"), sidecarPrePull("sidecar:v1")}) ||
		!reflect.DeepEqual(nodes, []string{"node-a", "node-b", "node-e"}) {
		t.Errorf("prePullNeeded() = %v %v", images, nodes)
	}

	never := restartSS("t1-pool-0", "minio:v2")
	never.Spec.Template.Spec.Containers[0].ImagePullPolicy = corev1.PullNever
	never.Spec.Template.Spec.Containers[1].ImagePullPolicy = corev1.PullNever
	view.desired["t1-pool-0"] = never
	if _, nodes := prePullNeeded(view); len(nodes) != 0 {
		t.Errorf("pull policy Never: nodes %v", nodes)
	}

	// an Operator upgrade: only the sidecar image changes
	upgraded := restartSS("t1-pool-0", "minio:v1")
	upgraded.Spec.Template.Spec.Containers[1].Image = "sidecar:v2"
	view = &restartView{
		desired: map[string]*appsv1.StatefulSet{"t1-pool-0": upgraded},
		states: []restarts.PodState{
			{Pod: readyPod("p0", "node-a"), Template: &oldTemplate, Class: restarts.ClassSidecar},
			{Pod: readyPod("p1", "node-b"), Template: &upgraded.Spec.Template, Class: restarts.ClassNone},
		},
	}
	images, nodes = prePullNeeded(view)
	if !reflect.DeepEqual(images, []prePullImage{sidecarPrePull("sidecar:v2")}) || !reflect.DeepEqual(nodes, []string{"node-a"}) {
		t.Errorf("sidecar only: prePullNeeded() = %v %v", images, nodes)
	}
}

func TestPrePullPod(t *testing.T) {
	tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", UID: "tenant-uid"}}
	template := restartTemplate("minio:v2")
	template.Spec.Containers[0].SecurityContext = &corev1.SecurityContext{RunAsNonRoot: new(bool)}
	pod := prePullPod(tenant, &template, "0123456789abcdef", []prePullImage{minioPrePull("minio:v2")}, "node-a")

	// named after the node, so that a sync finds the pod of a node again
	// whatever the other nodes are
	if pod.Name != prePullPodName(tenant, "0123456789abcdef", "node-a") || !strings.HasPrefix(pod.Name, "t1-prepull-01234567-") || pod.Spec.NodeName != "node-a" {
		t.Errorf("pod %s on %s", pod.Name, pod.Spec.NodeName)
	}
	if pod.Name == prePullPodName(tenant, "0123456789abcdef", "node-b") {
		t.Errorf("two nodes share the pod name %s", pod.Name)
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
	if !reflect.DeepEqual(ctr.Command, []string{"minio"}) || !reflect.DeepEqual(ctr.Args, []string{"--version"}) {
		t.Errorf("command %v %v", ctr.Command, ctr.Args)
	}

	// one container per image, each with the security context of the
	// container it is the new image of
	template.Spec.Containers[1].SecurityContext = &corev1.SecurityContext{ReadOnlyRootFilesystem: new(bool)}
	pod = prePullPod(tenant, &template, "0123456789abcdef", []prePullImage{
		minioPrePull("minio:v2"),
		{container: "sidecar", image: "operator-sidecar:v2", args: []string{"--version"}},
	}, "node-a")
	if len(pod.Spec.Containers) != 2 || pod.Spec.Containers[0].Name == pod.Spec.Containers[1].Name {
		t.Fatalf("containers %v", pod.Spec.Containers)
	}
	second := pod.Spec.Containers[1]
	if second.Image != "operator-sidecar:v2" || second.Command != nil || second.SecurityContext == nil || second.SecurityContext.ReadOnlyRootFilesystem == nil {
		t.Errorf("second container %+v", second)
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

// An expansion is not held back by the tenant's health: the new pool's
// servers wait for the others, so it is not green until the restart is done.
func TestRestartPreconditionsExpanding(t *testing.T) {
	live := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "t1-pool-0", Namespace: "ns"},
		Spec:       appsv1.StatefulSetSpec{PodManagementPolicy: appsv1.ParallelPodManagement, Template: restartTemplate("minio:v1")},
	}
	view := &restartView{class: restarts.ClassServers, desired: map[string]*appsv1.StatefulSet{live.Name: live}}
	tenant := &miniov2.Tenant{Status: miniov2.TenantStatus{HealthStatus: miniov2.HealthStatusYellow}}
	c := &Controller{}
	p := c.restartPreconditions(tenant, []restartPool{{live: live}}, view)
	if blockers := p.Check(); len(blockers) != 1 {
		t.Errorf("blockers %v, want TenantNotHealthy", blockers)
	}
	p.Expanding = true
	if blockers := p.Check(); len(blockers) != 0 {
		t.Errorf("expanding: blockers %v, want none", blockers)
	}
}

func quotaError() error {
	return k8serrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "t1-pool-0-restart-check",
		errors.New("exceeded quota: tenant, requested: pods=1, used: pods=4, limited: pods=4"))
}

// A quota with no room for one more pod does not fail the validation of a
// restart that replaces pods with the same resources; it does when the new
// template asks for more, and any other refusal does.
func TestValidateRestartQuota(t *testing.T) {
	ss := restartSS("t1-pool-0", "minio:v1")
	ss.UID = "uid-ss"
	pod := func(name string) *corev1.Pod {
		p := readyPod(name, "node-a")
		p.Namespace = "ns"
		p.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(ss, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))}
		return p
	}
	sized := func(cpu, memory, limitCPU string) corev1.PodTemplateSpec {
		tmpl := restartTemplate("minio:v2")
		tmpl.Spec.Containers[0].Resources = corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(memory)},
		}
		if limitCPU != "" {
			tmpl.Spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(limitCPU)}
		}
		return tmpl
	}
	old := sized("1", "2Gi", "2")
	old.Spec.Containers[0].Image = "minio:v1"
	withPriority := sized("1", "2Gi", "2")
	withPriority.Spec.PriorityClassName = "storage-critical"
	withGPU := sized("1", "2Gi", "2")
	withGPU.Spec.Containers[0].Resources.Requests["nvidia.com/gpu"] = resource.MustParse("1")
	for _, tt := range []struct {
		name    string
		desired corev1.PodTemplateSpec
		refusal error
		wantErr bool
	}{
		{"accepted", sized("2", "4Gi", "4"), nil, false},
		{"quota full, same resources", sized("1", "2Gi", "2"), quotaError(), false},
		{"quota full, more resources", sized("2", "2Gi", "2"), quotaError(), true},
		// lowering the requests frees quota: the restart needs no room
		{"quota full, fewer resources", sized("500m", "1Gi", "1"), quotaError(), false},
		{"quota full, less cpu but more memory", sized("500m", "4Gi", "2"), quotaError(), true},
		{"quota full, a resource added", withGPU, quotaError(), true},
		{"quota full, a limit removed", sized("1", "2Gi", ""), quotaError(), true},
		{"quota full, another priority class", withPriority, quotaError(), true},
		{"refused by a policy", restartTemplate("minio:v2"), k8serrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "x", errors.New("violates PodSecurity")), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			client.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tt.refusal
			})
			desired := ss.DeepCopy()
			desired.Spec.Template = tt.desired
			view := &restartView{
				desired: map[string]*appsv1.StatefulSet{ss.Name: desired},
				live:    map[string]*appsv1.StatefulSet{ss.Name: ss},
				states: []restarts.PodState{
					{Pod: pod("t1-pool-0-0"), Class: restarts.ClassServersImage, Template: &old},
					{Pod: pod("t1-pool-0-1"), Class: restarts.ClassNone, Template: &tt.desired},
				},
			}
			c := &Controller{kubeClientSet: client}
			err := c.validateRestart(context.Background(), view)
			if (err != nil) != tt.wantErr {
				t.Errorf("error %v, want error: %v", err, tt.wantErr)
			}
		})
	}
}

// A quota refusal for a pool short of replicas stands: the restart needs
// room for its missing pods (fork note 38). Here a pool added to a tenant has
// none, then one of its two pods.
func TestValidateRestartQuotaPoolShortOfReplicas(t *testing.T) {
	pool0 := restartSS("t1-pool-0", "minio:v1")
	pool0.UID = "uid-ss-0"
	pool1 := restartSS("t1-pool-1", "minio:v1")
	pool1.UID = "uid-ss-1"
	old := restartTemplate("minio:v1")
	desired0 := pool0.DeepCopy()
	desired0.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "MINIO_CONFIG_ENV_FILE", Value: "/tmp/with-pool-1"}}
	pod := func(name string, ss *appsv1.StatefulSet) *corev1.Pod {
		p := readyPod(name, "node-a")
		p.Namespace = "ns"
		p.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(ss, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))}
		return p
	}
	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.(k8stesting.CreateActionImpl).GetObject().(*corev1.Pod).Name == "t1-pool-1-restart-check" {
			return true, nil, quotaError()
		}
		return true, action.(k8stesting.CreateActionImpl).GetObject(), nil
	})
	view := &restartView{
		desired: map[string]*appsv1.StatefulSet{pool0.Name: desired0, pool1.Name: pool1},
		live:    map[string]*appsv1.StatefulSet{pool0.Name: pool0, pool1.Name: pool1},
		states: []restarts.PodState{
			{Pod: pod("t1-pool-0-0", pool0), Class: restarts.ClassServers, Template: &old},
			{Pod: pod("t1-pool-0-1", pool0), Class: restarts.ClassServers, Template: &old},
		},
	}
	c := &Controller{kubeClientSet: client}
	if err := c.validateRestart(context.Background(), view); err == nil {
		t.Error("the new pool has none of its 2 pods and the quota refuses one: the validation passed")
	}
	view.states = append(view.states, restarts.PodState{Pod: pod("t1-pool-1-0", pool1), Class: restarts.ClassNone, Template: &pool1.Spec.Template})
	if err := c.validateRestart(context.Background(), view); err == nil {
		t.Error("the new pool has 1 of its 2 pods and the quota refuses one: the validation passed")
	}
	view.states = append(view.states, restarts.PodState{Pod: pod("t1-pool-1-1", pool1), Class: restarts.ClassNone, Template: &pool1.Spec.Template})
	if err := c.validateRestart(context.Background(), view); err != nil {
		t.Errorf("the new pool has all its pods, nothing grows: %v", err)
	}
	// A pod evicted or ended holds no quota (fork note 52): the pool is short
	// of it again, and its replacement needs room.
	for _, phase := range []corev1.PodPhase{corev1.PodFailed, corev1.PodSucceeded} {
		view.states[3].Pod = pod("t1-pool-1-1", pool1)
		view.states[3].Pod.Status.Phase = phase
		if err := c.validateRestart(context.Background(), view); err == nil {
			t.Errorf("the new pool has one pod %s, the quota refuses one: the validation passed", phase)
		}
	}
}

// An init container turned into a native sidecar (restartPolicy Always)
// counts on top of the containers: not within, with the same requests.
func TestResourcesWithinInitRestartPolicy(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	requests := corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}
	have := restartTemplate("minio:v1")
	have.Spec.Containers[0].Resources = requests
	have.Spec.InitContainers = []corev1.Container{{Name: "warm-up", Image: "busybox", Resources: requests}}
	want := *have.DeepCopy()
	if !resourcesWithin(&want, &have) {
		t.Error("the same template is not within")
	}
	want.Spec.InitContainers[0].RestartPolicy = &always
	if resourcesWithin(&want, &have) {
		t.Error("an init container turned into a native sidecar is within")
	}
}

// prePullTestPod is a pre-pull pod with one container per state; a zero
// state is a container the kubelet has not reported yet.
func prePullTestPod(node string, age time.Duration, phase corev1.PodPhase, reason string, states ...corev1.ContainerState) corev1.Pod {
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pull-" + node, CreationTimestamp: metav1.NewTime(time.Now().Add(-age))},
		Spec:       corev1.PodSpec{NodeName: node},
		Status:     corev1.PodStatus{Phase: phase, Reason: reason},
	}
	for i, state := range states {
		name := fmt.Sprintf("pull-%d", i)
		pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: name})
		if state != (corev1.ContainerState{}) {
			pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{Name: name, State: state})
		}
	}
	return pod
}

// prePullTestPodN is a pre-pull pod of n containers of which only the first
// is reported, in state.
func prePullTestPodN(node string, n int, state corev1.ContainerState) corev1.Pod {
	states := make([]corev1.ContainerState, n)
	states[0] = state
	return prePullTestPod(node, time.Second, corev1.PodPending, "", states...)
}

// The pre-pull is done when a pod has run on every node that needs the
// image; a pod its node refused, one that cannot pull and one that does not
// start are named, and a node without a pod is waited for.
func TestPrePullProgress(t *testing.T) {
	ran := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}
	backoff := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}
	creating := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}
	none := corev1.ContainerState{}
	for _, tt := range []struct {
		name     string
		pods     []corev1.Pod
		nodes    []string
		wantDone bool
		wantIn   []string
	}{
		{"every node pulled", []corev1.Pod{
			prePullTestPod("a", time.Second, corev1.PodFailed, "", ran),
			prePullTestPod("b", time.Second, corev1.PodRunning, "", corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}),
		}, []string{"a", "b"}, true, nil},
		{"a node without a pod yet", []corev1.Pod{prePullTestPod("a", time.Second, corev1.PodSucceeded, "", ran)}, []string{"a", "b"}, false, nil},
		{"a pod of a node no longer needed", []corev1.Pod{
			prePullTestPod("a", time.Second, corev1.PodSucceeded, "", ran),
			prePullTestPod("gone", time.Hour, corev1.PodPending, "", none),
		}, []string{"a"}, true, nil},
		{"refused by the kubelet", []corev1.Pod{prePullTestPod("a", time.Second, corev1.PodFailed, "OutOfcpu", none)}, []string{"a"}, false, []string{"pull-a on a: OutOfcpu"}},
		{"cannot pull", []corev1.Pod{prePullTestPod("a", time.Second, corev1.PodPending, "", backoff)}, []string{"a"}, false, []string{"ImagePullBackOff"}},
		{"starting", []corev1.Pod{prePullTestPod("a", time.Minute, corev1.PodPending, "", creating)}, []string{"a"}, false, nil},
		{"not started for long", []corev1.Pod{prePullTestPod("a", 7*time.Minute, corev1.PodPending, "", none)}, []string{"a"}, false, []string{"not started for 7m"}},
		{"one of two images pulled", []corev1.Pod{prePullTestPod("a", time.Second, corev1.PodPending, "", ran, backoff)}, []string{"a"}, false, []string{"ImagePullBackOff"}},
		{"two images, one not reported yet", []corev1.Pod{prePullTestPodN("a", 2, ran)}, []string{"a"}, false, nil},
		{"both images pulled", []corev1.Pod{prePullTestPod("a", time.Second, corev1.PodFailed, "", ran, ran)}, []string{"a"}, true, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			done, message := prePullProgress(tt.pods, tt.nodes, time.Now())
			if done != tt.wantDone {
				t.Errorf("done %v, want %v (%s)", done, tt.wantDone, message)
			}
			if len(tt.wantIn) == 0 && message != "" {
				t.Errorf("message %q, want none", message)
			}
			for _, want := range tt.wantIn {
				if !strings.Contains(message, want) {
					t.Errorf("message %q, want %q in it", message, want)
				}
			}
		})
	}
}

// prePull creates the missing pods, replaces a pod its node refused once it
// is older than the retry time, and returns the quota's refusal.
func TestPrePull(t *testing.T) {
	tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", UID: "tenant-uid"}}
	ss := restartSS("t1-pool-0", "minio:v2")
	view := &restartView{target: "0123456789abcdef", desired: map[string]*appsv1.StatefulSet{ss.Name: ss}}
	ctx := context.Background()

	refused := prePullPod(tenant, &ss.Spec.Template, view.target, []prePullImage{minioPrePull("minio:v2")}, "node-a")
	refused.CreationTimestamp = metav1.NewTime(time.Now().Add(-2 * prePullRetry))
	refused.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "OutOfpods"}
	client := fake.NewSimpleClientset(refused)
	c := &Controller{kubeClientSet: client}

	done, message, err := c.prePull(ctx, tenant, view, []prePullImage{minioPrePull("minio:v2")}, []string{"node-a", "node-b"})
	if err != nil || done || !strings.Contains(message, "OutOfpods") {
		t.Fatalf("done %v, message %q, error %v", done, message, err)
	}
	if _, err := client.CoreV1().Pods("ns").Get(ctx, refused.Name, metav1.GetOptions{}); !k8serrors.IsNotFound(err) {
		t.Errorf("the refused pod is still there: %v", err)
	}
	if _, err := client.CoreV1().Pods("ns").Get(ctx, prePullPodName(tenant, view.target, "node-b"), metav1.GetOptions{}); err != nil {
		t.Errorf("no pod for node-b: %v", err)
	}
	// the next sync puts a new pod on node-a
	if _, _, err := c.prePull(ctx, tenant, view, []prePullImage{minioPrePull("minio:v2")}, []string{"node-a", "node-b"}); err != nil {
		t.Fatal(err)
	}
	if again, err := client.CoreV1().Pods("ns").Get(ctx, refused.Name, metav1.GetOptions{}); err != nil || again.Status.Phase == corev1.PodFailed {
		t.Errorf("node-a has no new pod: %v", err)
	}

	client = fake.NewSimpleClientset()
	client.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, quotaError()
	})
	c = &Controller{kubeClientSet: client}
	if _, _, err := c.prePull(ctx, tenant, view, []prePullImage{minioPrePull("minio:v2")}, []string{"node-a"}); !k8serrors.IsForbidden(err) {
		t.Errorf("error %v, want the quota's refusal", err)
	}
}
