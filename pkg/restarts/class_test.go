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
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// poolTemplate is a pod template shaped like the one statefulsets.NewPool
// writes: the MinIO container, the sidecar, the init container and the
// configuration volume.
func poolTemplate() *corev1.PodTemplateSpec {
	return &corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      map[string]string{"v1.min.io/tenant": "t1", "v1.min.io/pool": "pool-0"},
			Annotations: map[string]string{"min.io/revision": "0"},
		},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{
				Name:  "validate-arguments",
				Image: "operator-sidecar:v1",
				Args:  []string{"validate", "--tenant", "t1"},
			}},
			Containers: []corev1.Container{
				{
					Name:  "minio",
					Image: "minio:v1",
					Args:  []string{"server", "--certs-dir", "/tmp/certs", "--console-address", ":9443"},
					Env:   []corev1.EnvVar{{Name: "MINIO_CONFIG_ENV_FILE", Value: "/tmp/minio/config.env"}},
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
					},
				},
				{
					Name:  "sidecar",
					Image: "operator-sidecar:v1",
					Args:  []string{"sidecar", "--tenant", "t1", "--config-name", "t1-env"},
				},
			},
			Volumes: []corev1.Volume{{
				Name: "configuration",
				VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{{Secret: &corev1.SecretProjection{
						LocalObjectReference: corev1.LocalObjectReference{Name: "t1-env"},
					}}},
				}},
			}},
		},
	}
}

func TestClassify(t *testing.T) {
	tests := []struct {
		name   string
		change func(*corev1.PodTemplateSpec)
		want   Class
	}{
		{"equal", func(*corev1.PodTemplateSpec) {}, ClassNone},
		{"pod label", func(p *corev1.PodTemplateSpec) { p.Labels["team"] = "storage" }, ClassMetadata},
		{"pod annotation", func(p *corev1.PodTemplateSpec) { p.Annotations["note"] = "x" }, ClassMetadata},
		{"sidecar and init image", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[1].Image = "operator-sidecar:v2"
			p.Spec.InitContainers[0].Image = "operator-sidecar:v2"
		}, ClassSidecar},
		{"init image only", func(p *corev1.PodTemplateSpec) { p.Spec.InitContainers[0].Image = "operator-sidecar:v2" }, ClassSidecar},
		{"sidecar args", func(p *corev1.PodTemplateSpec) { p.Spec.Containers[1].Args = append(p.Spec.Containers[1].Args, "--x") }, ClassTemplate},
		{"minio image", func(p *corev1.PodTemplateSpec) { p.Spec.Containers[0].Image = "minio:v2" }, ClassServersImage},
		{"minio image and label", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].Image = "minio:v2"
			p.Labels["team"] = "storage"
		}, ClassServersImage},
		{"minio and sidecar image", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].Image = "minio:v2"
			p.Spec.Containers[1].Image = "operator-sidecar:v2"
		}, ClassServersImage},
		{"minio args", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].Args = append(p.Spec.Containers[0].Args, "--json")
		}, ClassServers},
		{"minio env", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].Env = append(p.Spec.Containers[0].Env, corev1.EnvVar{Name: "MINIO_X", Value: "1"})
		}, ClassServers},
		{"minio envFrom", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}}}}
		}, ClassServers},
		{"configuration Secret", func(p *corev1.PodTemplateSpec) {
			p.Spec.Volumes[0].Projected.Sources[0].Secret.Name = "t1-config-0123456789abcdef"
		}, ClassServers},
		{"minio resources", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = resource.MustParse("2Gi")
		}, ClassTemplate},
		{"minio probe", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].ReadinessProbe = &corev1.Probe{PeriodSeconds: 5}
		}, ClassTemplate},
		{"node selector", func(p *corev1.PodTemplateSpec) { p.Spec.NodeSelector = map[string]string{"disk": "ssd"} }, ClassTemplate},
		{"user sidecar added", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: "warp", Image: "warp:v1"})
		}, ClassTemplate},
		{"minio image and resources", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].Image = "minio:v2"
			p.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = resource.MustParse("2Gi")
		}, ClassServers},
		{"minio image and args", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].Image = "minio:v2"
			p.Spec.Containers[0].Args = append(p.Spec.Containers[0].Args, "--json")
		}, ClassServers},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			from := poolTemplate()
			to := poolTemplate()
			tt.change(to)
			if got := Classify(from, to); got != tt.want {
				t.Errorf("Classify() = %s, want %s", got, tt.want)
			}
			// The inputs are not modified.
			if got := Classify(poolTemplate(), poolTemplate()); got != ClassNone {
				t.Errorf("Classify(equal) = %s after a run", got)
			}
		})
	}
}

// TestClassifyOneSided: the MinIO container or the configuration volume in
// only one of the two templates, in either direction.
func TestClassifyOneSided(t *testing.T) {
	tests := []struct {
		name   string
		change func(*corev1.PodTemplateSpec)
	}{
		{"configuration volume", func(p *corev1.PodTemplateSpec) { p.Spec.Volumes = nil }},
		{"minio container", func(p *corev1.PodTemplateSpec) { p.Spec.Containers = p.Spec.Containers[1:] }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			with := poolTemplate()
			without := poolTemplate()
			tt.change(without)
			if got := Classify(with, without); got != ClassServers {
				t.Errorf("removed: Classify() = %s, want %s", got, ClassServers)
			}
			if got := Classify(without, with); got != ClassServers {
				t.Errorf("added: Classify() = %s, want %s", got, ClassServers)
			}
		})
	}
}

func TestClassifyUnknownRevision(t *testing.T) {
	if got := Classify(nil, poolTemplate()); got != ClassServers {
		t.Errorf("Classify(nil, t) = %s, want Servers", got)
	}
}

func TestClassifyDoesNotModify(t *testing.T) {
	from := poolTemplate()
	to := poolTemplate()
	to.Spec.Containers[0].Image = "minio:v2"
	to.Labels["team"] = "storage"
	Classify(from, to)
	if from.Spec.Containers[0].Image != "minio:v1" || from.Labels["team"] != "" {
		t.Errorf("Classify modified its input: %+v", from)
	}
}

func TestCombine(t *testing.T) {
	tests := []struct {
		a, b, want Class
	}{
		{ClassNone, ClassNone, ClassNone},
		{ClassNone, ClassMetadata, ClassMetadata},
		{ClassMetadata, ClassSidecar, ClassSidecar},
		{ClassSidecar, ClassTemplate, ClassTemplate},
		{ClassServersImage, ClassMetadata, ClassServersImage},
		{ClassServersImage, ClassSidecar, ClassServersImage},
		{ClassServersImage, ClassTemplate, ClassServers},
		{ClassTemplate, ClassServersImage, ClassServers},
		{ClassServers, ClassMetadata, ClassServers},
	}
	for _, tt := range tests {
		if got := Combine(tt.a, tt.b); got != tt.want {
			t.Errorf("Combine(%s, %s) = %s, want %s", tt.a, tt.b, got, tt.want)
		}
	}
}
