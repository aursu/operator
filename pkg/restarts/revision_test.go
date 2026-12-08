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
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// revisionOf builds a ControllerRevision the way the StatefulSet controller
// does (getPatch in pkg/controller/statefulset/stateful_set_utils.go): the
// template under spec, marked "$patch": "replace".
func revisionOf(t *testing.T, name string, template *corev1.PodTemplateSpec) *appsv1.ControllerRevision {
	t.Helper()
	raw, err := json.Marshal(template)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]interface{}
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	obj["$patch"] = "replace"
	patch, err := json.Marshal(map[string]interface{}{"spec": map[string]interface{}{"template": obj}})
	if err != nil {
		t.Fatal(err)
	}
	return &appsv1.ControllerRevision{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name},
		Data:       runtime.RawExtension{Raw: patch},
	}
}

func TestTemplateFromRevision(t *testing.T) {
	want := poolTemplate()
	got, err := TemplateFromRevision(revisionOf(t, "t1-pool-0-abc", want))
	if err != nil {
		t.Fatal(err)
	}
	if c := Classify(got, want); c != ClassNone {
		t.Errorf("template from the revision differs from the original: %s", c)
	}
}

func TestTemplateFromRevisionErrors(t *testing.T) {
	for name, raw := range map[string][]byte{
		"no data":     nil,
		"not JSON":    []byte("{"),
		"no template": []byte(`{"spec":{}}`),
	} {
		t.Run(name, func(t *testing.T) {
			r := &appsv1.ControllerRevision{Data: runtime.RawExtension{Raw: raw}}
			if _, err := TemplateFromRevision(r); err == nil {
				t.Error("no error")
			}
		})
	}
}

func TestPodRevision(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"controller-revision-hash": "t1-pool-0-abc"}}}
	if got := PodRevision(pod); got != "t1-pool-0-abc" {
		t.Errorf("PodRevision() = %q", got)
	}
	if got := PodRevision(&corev1.Pod{}); got != "" {
		t.Errorf("PodRevision(no labels) = %q", got)
	}
}

func TestTargetHash(t *testing.T) {
	base := map[string]*corev1.PodTemplateSpec{"t1-pool-0": poolTemplate(), "t1-pool-1": poolTemplate()}
	h1, err := TargetHash(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(h1) != 16 {
		t.Errorf("hash %q is not 16 characters", h1)
	}
	for i := 0; i < 20; i++ {
		h, _ := TargetHash(map[string]*corev1.PodTemplateSpec{"t1-pool-1": poolTemplate(), "t1-pool-0": poolTemplate()})
		if h != h1 {
			t.Fatalf("hash not stable: %q vs %q", h, h1)
		}
	}

	changed := map[string]*corev1.PodTemplateSpec{"t1-pool-0": poolTemplate(), "t1-pool-1": poolTemplate()}
	changed["t1-pool-1"].Spec.Containers[0].Image = "minio:v2"
	if h, _ := TargetHash(changed); h == h1 {
		t.Error("a changed template gives the same hash")
	}

	renamed := map[string]*corev1.PodTemplateSpec{"t1-pool-0": poolTemplate(), "t1-pool-2": poolTemplate()}
	if h, _ := TargetHash(renamed); h == h1 {
		t.Error("another pool name gives the same hash")
	}

	if _, err := TargetHash(nil); err == nil {
		t.Error("no error for no templates")
	}
}
