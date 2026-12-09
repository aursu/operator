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
	"errors"
	"fmt"
	"sort"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// In-place image patch (fork note 31). A change of the class ServersImage or
// Sidecar changes only container images (and maybe pod metadata). The
// kubelet restarts a container whose image changes in a live pod, and only
// that container: the pod keeps its UID, its volumes and its place, and the
// init container does not run again. The Operator therefore patches such a
// pod instead of deleting it, and moves its controller-revision-hash label
// to the update revision in the same write, so the StatefulSet counts it as
// updated.

// PatchRecord is the value of the pod annotation
// miniov2.RestartPatchedAnnotation.
type PatchRecord struct {
	// Target is the restart target the pod was patched for.
	Target string `json:"target"`
	// Containers maps each container whose image the patch changed to its
	// container ID before the patch; "" when it had none.
	Containers map[string]string `json:"containers"`
}

// patchedImage reports whether an in-place patch changes the image of the
// pod container name: the MinIO container and the Operator's own.
func patchedImage(name string) bool {
	return name == miniov2.MinIOServerName || operatorImageContainers[name]
}

// InPlacePod returns a copy of pod brought from the template of its own
// revision, from, to the target template to, without a restart of anything
// but the containers whose image changes:
//   - the images of the MinIO container, the sidecar and the init container
//     taken from to (the init container's image changes nothing in a
//     running pod: it keeps the live pod equal to its revision);
//   - the labels and annotations of from replaced by those of to, the
//     pod's own other keys kept;
//   - the controller-revision-hash label set to revision, the pool's update
//     revision;
//   - the annotation miniov2.RestartPatchedAnnotation recording target and
//     the current ID of every container whose image changes.
//
// It refuses a change that needs a new pod (the classes Template and
// Servers). The caller writes the result with Update: the resourceVersion
// it carries turns a stale copy into a conflict.
func InPlacePod(pod *corev1.Pod, from, to *corev1.PodTemplateSpec, revision, target string) (*corev1.Pod, error) {
	if from == nil || to == nil {
		return nil, errors.New("the pod's revision is unknown")
	}
	if class := Classify(from, to); class == ClassTemplate || class == ClassServers {
		return nil, fmt.Errorf("a change of the class %s cannot be patched in place", class)
	}
	out := pod.DeepCopy()
	record := PatchRecord{Target: target, Containers: map[string]string{}}
	for i := range out.Spec.Containers {
		ctr := &out.Spec.Containers[i]
		want := container(to.Spec.Containers, ctr.Name)
		if !patchedImage(ctr.Name) || want == nil || want.Image == ctr.Image {
			continue
		}
		ctr.Image = want.Image
		record.Containers[ctr.Name] = containerID(pod, ctr.Name)
	}
	for i := range out.Spec.InitContainers {
		ctr := &out.Spec.InitContainers[i]
		if want := container(to.Spec.InitContainers, ctr.Name); operatorImageContainers[ctr.Name] && want != nil {
			ctr.Image = want.Image
		}
	}
	out.Labels = TargetMetadata(out.Labels, from.Labels, to.Labels)
	out.Labels[appsv1.ControllerRevisionHashLabelKey] = revision
	out.Annotations = TargetMetadata(out.Annotations, from.Annotations, to.Annotations)
	raw, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	out.Annotations[miniov2.RestartPatchedAnnotation] = string(raw)
	return out, nil
}

// TargetMetadata returns the labels (or annotations) live of a pod with
// those of its revision's template, from, replaced by those of the target
// template, to: a key in from but not in to is removed, every key of to is
// set, any other key of the pod is kept. The result is never nil.
func TargetMetadata(live, from, to map[string]string) map[string]string {
	out := make(map[string]string, len(live)+len(to))
	for k, v := range live {
		out[k] = v
	}
	for k := range from {
		if _, ok := to[k]; !ok {
			delete(out, k)
		}
	}
	for k, v := range to {
		out[k] = v
	}
	return out
}

// PatchVerified reports whether the in-place patch of pod for target has
// taken effect: every container the patch changed runs, under another
// container ID than before the patch. A pod without a record of a patch for
// target was not patched for it and has nothing to verify. Otherwise the
// reason names the first container that has not restarted yet.
func PatchVerified(pod *corev1.Pod, target string) (bool, string) {
	raw, ok := pod.Annotations[miniov2.RestartPatchedAnnotation]
	if !ok {
		return true, ""
	}
	var record PatchRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil || record.Target != target {
		return true, ""
	}
	names := make([]string, 0, len(record.Containers))
	for name := range record.Containers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		status := containerStatus(pod, name)
		if status == nil || status.State.Running == nil || status.ContainerID == "" || status.ContainerID == record.Containers[name] {
			return false, fmt.Sprintf("container %s of pod %s has not restarted on its new image yet", name, pod.Name)
		}
	}
	return true, ""
}

// PatchedFor reports whether pod carries the record of an in-place patch for
// target. A pod on the target without it was created on the target (re-created
// after a deletion, or there before the restart), not patched.
func PatchedFor(pod *corev1.Pod, target string) bool {
	raw, ok := pod.Annotations[miniov2.RestartPatchedAnnotation]
	if !ok {
		return false
	}
	var record PatchRecord
	return json.Unmarshal([]byte(raw), &record) == nil && record.Target == target
}

// ImagesRewritten reports whether a live image of the MinIO container, the
// sidecar or the init container differs from the image of the pod's own
// revision, from. Then something rewrites images when pods are created (a
// mutating webhook), and an image patched in place would not be the image
// that webhook makes: such a pod is deleted instead (fork note 22).
func ImagesRewritten(pod *corev1.Pod, from *corev1.PodTemplateSpec) bool {
	if from == nil {
		return false
	}
	for _, ctr := range pod.Spec.Containers {
		if want := container(from.Spec.Containers, ctr.Name); patchedImage(ctr.Name) && want != nil && want.Image != ctr.Image {
			return true
		}
	}
	for _, ctr := range pod.Spec.InitContainers {
		if want := container(from.Spec.InitContainers, ctr.Name); operatorImageContainers[ctr.Name] && want != nil && want.Image != ctr.Image {
			return true
		}
	}
	return false
}

func containerStatus(pod *corev1.Pod, name string) *corev1.ContainerStatus {
	for i := range pod.Status.ContainerStatuses {
		if pod.Status.ContainerStatuses[i].Name == name {
			return &pod.Status.ContainerStatuses[i]
		}
	}
	return nil
}

// containerID is the ID of the pod's current container name, running or
// not; "" when it has none.
func containerID(pod *corev1.Pod, name string) string {
	if status := containerStatus(pod, name); status != nil {
		return status.ContainerID
	}
	return ""
}
