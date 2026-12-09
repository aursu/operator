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

package restarts

import (
	"reflect"
	"sort"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func poolSS(name string, policy appsv1.PodManagementPolicyType, probe bool) *appsv1.StatefulSet {
	ss := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: appsv1.StatefulSetSpec{
			PodManagementPolicy: policy,
			Template:            *poolTemplate(),
		},
	}
	if probe {
		ss.Spec.Template.Spec.Containers[0].ReadinessProbe = &corev1.Probe{PeriodSeconds: 5}
	}
	return ss
}

func kesSS(settled bool) *appsv1.StatefulSet {
	replicas := int32(2)
	ss := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "t1-kes", Generation: 3},
		Spec:       appsv1.StatefulSetSpec{Replicas: &replicas},
		Status:     appsv1.StatefulSetStatus{ObservedGeneration: 3, UpdatedReplicas: 2, ReadyReplicas: 2},
	}
	if !settled {
		ss.Status.ReadyReplicas = 1
	}
	return ss
}

func kesScaledToZero() *appsv1.StatefulSet {
	ss := kesSS(true)
	zero := int32(0)
	ss.Spec.Replicas = &zero
	ss.Status.UpdatedReplicas, ss.Status.ReadyReplicas = 0, 0
	return ss
}

func blockers(m map[Blocker]string) []string {
	var out []string
	for b, detail := range m {
		if detail == "" {
			out = append(out, "no detail for "+string(b))
		}
		out = append(out, string(b))
	}
	sort.Strings(out)
	return out
}

func TestPreconditions(t *testing.T) {
	parallel := poolSS("t1-pool-0", appsv1.ParallelPodManagement, true)
	orderedProbe := poolSS("t1-pool-1", appsv1.OrderedReadyPodManagement, true)
	orderedNoProbe := poolSS("t1-pool-1", appsv1.OrderedReadyPodManagement, false)

	tests := []struct {
		name string
		p    Preconditions
		want []string
	}{
		{"nothing to restart, red", Preconditions{Class: ClassNone, Health: miniov2.HealthStatusRed}, nil},
		{"metadata, red", Preconditions{Class: ClassMetadata, Health: miniov2.HealthStatusRed}, nil},
		{"template, green", Preconditions{Class: ClassTemplate, Health: miniov2.HealthStatusGreen, Pools: []*appsv1.StatefulSet{parallel}}, nil},
		{"template, yellow", Preconditions{Class: ClassTemplate, Health: miniov2.HealthStatusYellow}, []string{"TenantNotHealthy"}},
		{"servers, health unknown", Preconditions{Class: ClassServers, Health: ""}, []string{"TenantNotHealthy"}},
		{"servers, red: down anyway", Preconditions{Class: ClassServers, Health: miniov2.HealthStatusRed}, nil},
		{"servers image, red: down anyway", Preconditions{Class: ClassServersImage, Health: miniov2.HealthStatusRed}, nil},
		{"servers, yellow", Preconditions{Class: ClassServers, Health: miniov2.HealthStatusYellow}, []string{"TenantNotHealthy"}},
		{"template, red", Preconditions{Class: ClassTemplate, Health: miniov2.HealthStatusRed}, []string{"TenantNotHealthy"}},
		{"sidecar, KES not ready", Preconditions{Class: ClassSidecar, Health: miniov2.HealthStatusGreen, KES: kesSS(false)}, []string{"KESNotReady"}},
		{"servers, KES ready", Preconditions{Class: ClassServers, Health: miniov2.HealthStatusGreen, KES: kesSS(true)}, nil},
		{"servers, OrderedReady with probe", Preconditions{
			Class: ClassServers, Health: miniov2.HealthStatusGreen,
			Pools: []*appsv1.StatefulSet{parallel, orderedProbe},
		}, []string{"OrderedReadyWithProbe"}},
		{"servers image, OrderedReady with probe", Preconditions{
			Class: ClassServersImage, Health: miniov2.HealthStatusGreen,
			Pools: []*appsv1.StatefulSet{orderedProbe},
		}, []string{"OrderedReadyWithProbe"}},
		{"servers, OrderedReady without probe", Preconditions{
			Class: ClassServers, Health: miniov2.HealthStatusGreen,
			Pools: []*appsv1.StatefulSet{orderedNoProbe},
		}, nil},
		{"template, OrderedReady with probe", Preconditions{
			Class: ClassTemplate, Health: miniov2.HealthStatusGreen,
			Pools: []*appsv1.StatefulSet{orderedProbe},
		}, nil},
		{"servers, OrderedReady, the change adds the probe", Preconditions{
			Class: ClassServers, Health: miniov2.HealthStatusGreen,
			Pools:   []*appsv1.StatefulSet{orderedNoProbe},
			Desired: map[string]*corev1.PodTemplateSpec{orderedNoProbe.Name: &orderedProbe.Spec.Template},
		}, []string{"OrderedReadyWithProbe"}},
		{"servers, OrderedReady, the change removes the probe", Preconditions{
			Class: ClassServers, Health: miniov2.HealthStatusGreen,
			Pools:   []*appsv1.StatefulSet{orderedProbe},
			Desired: map[string]*corev1.PodTemplateSpec{orderedProbe.Name: &orderedNoProbe.Spec.Template},
		}, []string{"OrderedReadyWithProbe"}},
		{"servers, Parallel, the change adds the probe", Preconditions{
			Class: ClassServers, Health: miniov2.HealthStatusGreen,
			Pools:   []*appsv1.StatefulSet{poolSS("t1-pool-0", appsv1.ParallelPodManagement, false)},
			Desired: map[string]*corev1.PodTemplateSpec{"t1-pool-0": &parallel.Spec.Template},
		}, nil},
		{"servers, KES scaled to zero", Preconditions{Class: ClassServers, Health: miniov2.HealthStatusGreen, KES: kesScaledToZero()}, []string{"KESNotReady"}},
		{"everything", Preconditions{
			Class: ClassServers, Health: miniov2.HealthStatusYellow, KES: kesSS(false),
			Pools: []*appsv1.StatefulSet{orderedProbe},
		}, []string{"KESNotReady", "OrderedReadyWithProbe", "TenantNotHealthy"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := blockers(tt.p.Check()); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Check() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStatefulSetSettled(t *testing.T) {
	if !StatefulSetSettled(kesSS(true)) {
		t.Error("settled StatefulSet reported as not settled")
	}
	if StatefulSetSettled(kesSS(false)) {
		t.Error("StatefulSet with a pod not Ready reported as settled")
	}
	stale := kesSS(true)
	stale.Generation = 4
	if StatefulSetSettled(stale) {
		t.Error("StatefulSet with an unobserved generation reported as settled")
	}
	if StatefulSetSettled(kesScaledToZero()) {
		t.Error("StatefulSet scaled to zero reported as settled")
	}
}
