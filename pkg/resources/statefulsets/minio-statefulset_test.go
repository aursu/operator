// This file is part of MinIO Operator
// Copyright (c) 2020 MinIO, Inc.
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

package statefulsets

import (
	"reflect"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
)

func TestGetContainerArgs(t *testing.T) {
	type args struct {
		t             *miniov2.Tenant
		hostsTemplate string
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{
			name: "Empty Tenant",
			args: args{
				t:             &miniov2.Tenant{},
				hostsTemplate: "",
			},
			want: nil,
		},
		{
			name: "One Pool Tenant",
			args: args{
				t: &miniov2.Tenant{
					ObjectMeta: metav1.ObjectMeta{
						Name: "minio",
					},
					Spec: miniov2.TenantSpec{
						Pools: []miniov2.Pool{
							{
								Servers:             4,
								VolumesPerServer:    4,
								VolumeClaimTemplate: nil,
							},
						},
					},
				},
				hostsTemplate: "",
			},
			want: []string{
				"https://minio-ss-0-{0...3}.minio-hl..svc.cluster.local/export{0...3}",
			},
		},
		{
			name: "One Pool Tenant With Named Pool",
			args: args{
				t: &miniov2.Tenant{
					ObjectMeta: metav1.ObjectMeta{
						Name: "minio",
					},
					Spec: miniov2.TenantSpec{
						Pools: []miniov2.Pool{
							{
								Name:                "pool-0",
								Servers:             4,
								VolumesPerServer:    4,
								VolumeClaimTemplate: nil,
							},
						},
					},
				},
				hostsTemplate: "",
			},
			want: []string{
				"https://minio-pool-0-{0...3}.minio-hl..svc.cluster.local/export{0...3}",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// ensure defaults
			tt.args.t.EnsureDefaults()

			if got := GetContainerArgs(tt.args.t, tt.args.hostsTemplate); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("GetContainerArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}

// The sidecar's readiness probe starts at once and polls every second (fork note 21): an
// initial delay was added to every pod of an all-pods restart under OrderedReady.
func TestSidecarReadinessProbe(t *testing.T) {
	t.Setenv(SidecarImageEnv, "example.com/operator-sidecar:test")
	tenant := &miniov2.Tenant{Spec: miniov2.TenantSpec{Configuration: &corev1.LocalObjectReference{Name: "t-env-configuration"}}}
	c := getSideCarContainer(tenant, &miniov2.Pool{Name: "pool-0"})
	p := c.ReadinessProbe
	if p == nil || p.HTTPGet == nil {
		t.Fatalf("sidecar readiness probe = %+v, want an HTTP GET probe", p)
	}
	if p.HTTPGet.Path != "/ready" || p.HTTPGet.Port.IntVal != 4444 {
		t.Errorf("probe target = %s:%d, want /ready:4444", p.HTTPGet.Path, p.HTTPGet.Port.IntVal)
	}
	if p.InitialDelaySeconds != 0 || p.PeriodSeconds != 1 || p.FailureThreshold != 1 {
		t.Errorf("initialDelay/period/failureThreshold = %d/%d/%d, want 0/1/1",
			p.InitialDelaySeconds, p.PeriodSeconds, p.FailureThreshold)
	}
}

// The pool StatefulSets are on OnDelete: the Operator restarts the pods
// (fork note 22). The restarts annotation of older Operators no longer keeps
// RollingUpdate (fork note 73).
func TestNewPoolUpdateStrategy(t *testing.T) {
	t.Setenv(SidecarImageEnv, "example.com/operator-sidecar:test")
	for _, tt := range []struct {
		name        string
		annotations map[string]string
		want        appsv1.StatefulSetUpdateStrategyType
	}{
		{"default", nil, appsv1.OnDeleteStatefulSetStrategyType},
		{"statefulset", map[string]string{miniov2.RestartsAnnotation: miniov2.RestartsStatefulSet}, appsv1.OnDeleteStatefulSetStrategyType},
		{"other value", map[string]string{miniov2.RestartsAnnotation: "operator"}, appsv1.OnDeleteStatefulSetStrategyType},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool := miniov2.Pool{Name: "pool-0", Servers: 4, VolumesPerServer: 2}
			tenant := &miniov2.Tenant{
				ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", Annotations: tt.annotations},
				Spec: miniov2.TenantSpec{
					Image:         "minio:v1",
					Configuration: &corev1.LocalObjectReference{Name: "t1-env-configuration"},
					Pools:         []miniov2.Pool{pool},
				},
			}
			ss := NewPool(&NewPoolArgs{Tenant: tenant, Pool: &pool, PoolStatus: &miniov2.PoolStatus{}, ServiceName: "t1-hl"})
			if got := ss.Spec.UpdateStrategy.Type; got != tt.want {
				t.Errorf("update strategy %q, want %q", got, tt.want)
			}
		})
	}
}

// The configuration volume carries only config.env of the rendered Secret,
// with or without a configuration Secret of the tenant; the init container
// reads it, the sidecar no longer does (fork note 27).
func TestNewPoolRenderedConfiguration(t *testing.T) {
	t.Setenv(SidecarImageEnv, "example.com/operator-sidecar:test")
	for _, configured := range []bool{true, false} {
		pool := miniov2.Pool{Name: "pool-0", Servers: 4, VolumesPerServer: 2}
		tenant := &miniov2.Tenant{
			ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns"},
			Spec:       miniov2.TenantSpec{Image: "minio:v1", Pools: []miniov2.Pool{pool}},
		}
		if configured {
			tenant.Spec.Configuration = &corev1.LocalObjectReference{Name: "t1-env-configuration"}
		}
		ss := NewPool(&NewPoolArgs{Tenant: tenant, Pool: &pool, PoolStatus: &miniov2.PoolStatus{}, ServiceName: "t1-hl", ConfigurationSecret: "t1-config-0123456789abcdef"})
		spec := ss.Spec.Template.Spec

		var sources []corev1.VolumeProjection
		for _, v := range spec.Volumes {
			if v.Name == "configuration" && v.Projected != nil {
				sources = v.Projected.Sources
			}
		}
		if len(sources) != 1 || sources[0].Secret == nil || sources[0].Secret.Name != "t1-config-0123456789abcdef" ||
			len(sources[0].Secret.Items) != 1 || sources[0].Secret.Items[0].Key != "config.env" {
			t.Errorf("configured=%v: configuration volume %+v, want config.env of t1-config-0123456789abcdef", configured, sources)
		}

		mounts := func(c corev1.Container) bool {
			for _, m := range c.VolumeMounts {
				if m.Name == "configuration" {
					return true
				}
			}
			return false
		}
		for _, c := range spec.InitContainers {
			if c.Name == "validate-arguments" && !mounts(c) {
				t.Errorf("configured=%v: the init container does not mount the configuration", configured)
			}
		}
		for _, c := range spec.Containers {
			if c.Name != "sidecar" {
				continue
			}
			if mounts(c) {
				t.Errorf("configured=%v: the sidecar mounts the configuration", configured)
			}
			for _, arg := range c.Args {
				if arg == "--config-name" {
					t.Errorf("configured=%v: sidecar args %v", configured, c.Args)
				}
			}
		}
	}
}
