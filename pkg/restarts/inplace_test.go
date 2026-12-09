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
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// livePod is a pod the StatefulSet created from template under revision,
// with what the StatefulSet controller and admission add to it, and the
// MinIO and sidecar containers running.
func livePod(template *corev1.PodTemplateSpec, revision string) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: *template.ObjectMeta.DeepCopy(),
		Spec:       *template.Spec.DeepCopy(),
	}
	pod.Name = "t1-pool-0-0"
	pod.ResourceVersion = "42"
	pod.Labels["controller-revision-hash"] = revision
	pod.Labels["statefulset.kubernetes.io/pod-name"] = pod.Name
	pod.Annotations["admission.example/seen"] = "yes"
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{
		{Name: "minio", ContainerID: "containerd://minio-1", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
		{Name: "sidecar", ContainerID: "containerd://sidecar-1", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
	}
	return pod
}

func patchRecord(t *testing.T, pod *corev1.Pod) PatchRecord {
	t.Helper()
	var record PatchRecord
	if err := json.Unmarshal([]byte(pod.Annotations[miniov2.RestartPatchedAnnotation]), &record); err != nil {
		t.Fatalf("annotation %q: %v", pod.Annotations[miniov2.RestartPatchedAnnotation], err)
	}
	return record
}

func TestInPlacePodServersImage(t *testing.T) {
	from := poolTemplate()
	from.Labels["old"] = "x"
	to := poolTemplate()
	to.Spec.Containers[0].Image = "minio:v2"
	to.Spec.Containers[1].Image = "operator-sidecar:v2"
	to.Spec.InitContainers[0].Image = "operator-sidecar:v2"
	to.Labels["team"] = "storage"
	to.Annotations["min.io/revision"] = "1"
	pod := livePod(from, "rev-1")

	out, err := InPlacePod(pod, from, to, "rev-2", "target-2")
	if err != nil {
		t.Fatal(err)
	}
	if out.Spec.Containers[0].Image != "minio:v2" || out.Spec.Containers[1].Image != "operator-sidecar:v2" ||
		out.Spec.InitContainers[0].Image != "operator-sidecar:v2" {
		t.Errorf("images %s, %s, init %s", out.Spec.Containers[0].Image, out.Spec.Containers[1].Image, out.Spec.InitContainers[0].Image)
	}
	if out.Labels["controller-revision-hash"] != "rev-2" || out.Labels["team"] != "storage" {
		t.Errorf("labels %v", out.Labels)
	}
	if _, ok := out.Labels["old"]; ok {
		t.Errorf("a label only the old template had is kept: %v", out.Labels)
	}
	// keys the pod got from the StatefulSet controller and admission stay
	if out.Labels["statefulset.kubernetes.io/pod-name"] != pod.Name || out.Annotations["admission.example/seen"] != "yes" {
		t.Errorf("the pod's own keys are lost: %v %v", out.Labels, out.Annotations)
	}
	if out.Annotations["min.io/revision"] != "1" {
		t.Errorf("annotations %v", out.Annotations)
	}
	if out.ResourceVersion != "42" {
		t.Errorf("resourceVersion %q: the Update must carry the one the pod was read with", out.ResourceVersion)
	}
	record := patchRecord(t, out)
	want := PatchRecord{Target: "target-2", Containers: map[string]string{
		"minio":   "containerd://minio-1",
		"sidecar": "containerd://sidecar-1",
	}}
	if !reflect.DeepEqual(record, want) {
		t.Errorf("record %+v, want %+v", record, want)
	}
	// the input is not changed
	if pod.Spec.Containers[0].Image != "minio:v1" || pod.Labels["controller-revision-hash"] != "rev-1" {
		t.Errorf("the pod passed in was changed")
	}
}

// Only the containers whose image changes are recorded: for a sidecar-only
// change MinIO must not be waited for, it does not restart.
func TestInPlacePodSidecar(t *testing.T) {
	from := poolTemplate()
	to := poolTemplate()
	to.Spec.Containers[1].Image = "operator-sidecar:v2"
	to.Spec.InitContainers[0].Image = "operator-sidecar:v2"

	out, err := InPlacePod(livePod(from, "rev-1"), from, to, "rev-2", "target-2")
	if err != nil {
		t.Fatal(err)
	}
	if out.Spec.Containers[0].Image != "minio:v1" {
		t.Errorf("MinIO image %s", out.Spec.Containers[0].Image)
	}
	record := patchRecord(t, out)
	if !reflect.DeepEqual(record.Containers, map[string]string{"sidecar": "containerd://sidecar-1"}) {
		t.Errorf("containers %v", record.Containers)
	}
}

func TestInPlacePodRefused(t *testing.T) {
	from := poolTemplate()
	for _, tt := range []struct {
		name   string
		change func(*corev1.PodTemplateSpec)
	}{
		{"template", func(p *corev1.PodTemplateSpec) { p.Spec.Containers[0].Resources = corev1.ResourceRequirements{} }},
		{"servers", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].Args = append(p.Spec.Containers[0].Args, "--quiet")
		}},
		{"image and template", func(p *corev1.PodTemplateSpec) {
			p.Spec.Containers[0].Image = "minio:v2"
			p.Spec.NodeSelector = map[string]string{"disk": "nvme"}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			to := poolTemplate()
			tt.change(to)
			if _, err := InPlacePod(livePod(from, "rev-1"), from, to, "rev-2", "target-2"); err == nil {
				t.Errorf("a change that needs a new pod was patched in place")
			}
		})
	}
	if _, err := InPlacePod(livePod(from, "rev-1"), nil, from, "rev-2", "target-2"); err == nil {
		t.Errorf("a pod with an unknown revision was patched in place")
	}
}

func TestPatchVerified(t *testing.T) {
	from := poolTemplate()
	to := poolTemplate()
	to.Spec.Containers[0].Image = "minio:v2"
	to.Spec.Containers[1].Image = "operator-sidecar:v2"
	patched, err := InPlacePod(livePod(from, "rev-1"), from, to, "rev-2", "target-2")
	if err != nil {
		t.Fatal(err)
	}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}
	for _, tt := range []struct {
		name     string
		minio    corev1.ContainerStatus
		target   string
		want     bool
		wantName string
	}{
		{"not restarted yet", corev1.ContainerStatus{Name: "minio", ContainerID: "containerd://minio-1", State: running}, "target-2", false, "minio"},
		{"restarting", corev1.ContainerStatus{Name: "minio", ContainerID: "containerd://minio-1", State: waiting}, "target-2", false, "minio"},
		{"new container, not running", corev1.ContainerStatus{Name: "minio", ContainerID: "containerd://minio-2", State: waiting}, "target-2", false, "minio"},
		{"new container running", corev1.ContainerStatus{Name: "minio", ContainerID: "containerd://minio-2", State: running}, "target-2", true, ""},
		{"patched for another target", corev1.ContainerStatus{Name: "minio", ContainerID: "containerd://minio-1", State: running}, "target-3", true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pod := patched.DeepCopy()
			pod.Status.ContainerStatuses = []corev1.ContainerStatus{
				tt.minio,
				{Name: "sidecar", ContainerID: "containerd://sidecar-2", State: running},
			}
			ok, reason := PatchVerified(pod, tt.target)
			if ok != tt.want || (tt.wantName != "" && !strings.Contains(reason, "container "+tt.wantName)) {
				t.Errorf("verified %v (%q), want %v", ok, reason, tt.want)
			}
		})
	}
	// the sidecar is verified too, not only the first container
	pod := patched.DeepCopy()
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{
		{Name: "minio", ContainerID: "containerd://minio-2", State: running},
		{Name: "sidecar", ContainerID: "containerd://sidecar-1", State: running},
	}
	if ok, reason := PatchVerified(pod, "target-2"); ok || !strings.Contains(reason, "container sidecar") {
		t.Errorf("verified %v (%q) with the old sidecar running", ok, reason)
	}
	// a pod never patched has nothing to verify
	if ok, _ := PatchVerified(livePod(from, "rev-1"), "target-2"); !ok {
		t.Errorf("a pod without a patch record is not verified")
	}
}

func TestImagesRewritten(t *testing.T) {
	from := poolTemplate()
	if ImagesRewritten(livePod(from, "rev-1"), from) {
		t.Errorf("a pod equal to its revision counts as rewritten")
	}
	for _, tt := range []struct {
		name   string
		change func(*corev1.Pod)
	}{
		{"minio", func(p *corev1.Pod) { p.Spec.Containers[0].Image = "mirror.example/minio:v1" }},
		{"sidecar", func(p *corev1.Pod) { p.Spec.Containers[1].Image = "mirror.example/operator-sidecar:v1" }},
		{"init", func(p *corev1.Pod) { p.Spec.InitContainers[0].Image = "mirror.example/operator-sidecar:v1" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pod := livePod(from, "rev-1")
			tt.change(pod)
			if !ImagesRewritten(pod, from) {
				t.Errorf("a rewritten image is not seen")
			}
		})
	}
	// containers the Operator does not own may differ: an injected one, or
	// a user's sidecar whose image a webhook rewrote (InPlacePod leaves it)
	withLogger := poolTemplate()
	withLogger.Spec.Containers = append(withLogger.Spec.Containers, corev1.Container{Name: "logger", Image: "logger:v1"})
	pod := livePod(withLogger, "rev-1")
	pod.Spec.Containers[2].Image = "mirror.example/logger:v1"
	pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: "istio-proxy", Image: "proxy:v1"})
	if ImagesRewritten(pod, withLogger) {
		t.Errorf("a container the Operator does not own counts as a rewritten image")
	}
	if ImagesRewritten(pod, nil) {
		t.Errorf("an unknown revision counts as rewritten")
	}
}

func TestTargetMetadata(t *testing.T) {
	got := TargetMetadata(
		map[string]string{"keep": "1", "drop": "1", "change": "1"},
		map[string]string{"drop": "1", "change": "1"},
		map[string]string{"change": "2", "add": "1"},
	)
	want := map[string]string{"keep": "1", "change": "2", "add": "1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if TargetMetadata(nil, nil, nil) == nil {
		t.Errorf("nil map returned")
	}
}

func TestRevisionMatches(t *testing.T) {
	desired := poolTemplate()
	ok, err := RevisionMatches(revisionOf(t, "rev-2", desired), desired)
	if err != nil || !ok {
		t.Errorf("matches %v, %v", ok, err)
	}
	older := poolTemplate()
	older.Spec.Containers[0].Image = "minio:v0"
	if ok, err := RevisionMatches(revisionOf(t, "rev-1", older), desired); err != nil || ok {
		t.Errorf("an older revision matches: %v, %v", ok, err)
	}
	if _, err := RevisionMatches(&appsv1.ControllerRevision{}, desired); err == nil {
		t.Errorf("a revision without data gave no error")
	}
}
