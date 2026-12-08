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
	"fmt"
	"sort"
	"time"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// PodState is where one pod stands against the target template of its pool.
type PodState struct {
	Pod *corev1.Pod
	// Revision is the pod's own ControllerRevision name.
	Revision string
	// Template is the pod template of Revision; nil when the revision is
	// gone.
	Template *corev1.PodTemplateSpec
	// Class is the class of the change from the pod's revision to the
	// target. ClassNone: the pod is up to date.
	Class Class
	// Unstartable is set when the pod cannot start on its current revision;
	// Reason says why.
	Unstartable bool
	Reason      string
}

// ClassifyPool returns the state of every pod of one pool against the
// pool's target template. Each pod is classified by its own revision, never
// by the StatefulSet's currentRevision (before Kubernetes 1.37 OnDelete never
// advances it) and never by the live pod (admission adds to it). revisions
// are the pool's ControllerRevisions by name. A pod whose revision is not
// among them gets ClassServers.
func ClassifyPool(pods []*corev1.Pod, revisions map[string]*appsv1.ControllerRevision, target *corev1.PodTemplateSpec, limits Limits, now time.Time) ([]PodState, error) {
	templates := make(map[string]*corev1.PodTemplateSpec, len(revisions))
	states := make([]PodState, 0, len(pods))
	for _, pod := range pods {
		name := PodRevision(pod)
		template, seen := templates[name]
		if !seen {
			if revision, ok := revisions[name]; ok {
				var err error
				if template, err = TemplateFromRevision(revision); err != nil {
					return nil, err
				}
			}
			templates[name] = template
		}
		state := PodState{
			Pod:      pod,
			Revision: name,
			Template: template,
			Class:    Classify(template, target),
		}
		state.Unstartable, state.Reason = Unstartable(pod, limits, now)
		states = append(states, state)
	}
	sort.Slice(states, func(i, j int) bool { return states[i].Pod.Name < states[j].Pod.Name })
	return states, nil
}

// TenantClass returns the class of the tenant: the strongest among its pods.
func TenantClass(states []PodState) Class {
	class := ClassNone
	for _, state := range states {
		class = Combine(class, state.Class)
	}
	return class
}

// Limits say how long a pod may stay Pending, or Running without becoming
// Ready, before it counts as one that cannot start.
type Limits struct {
	Pending  time.Duration
	NotReady time.Duration
}

// DefaultLimits are the limits the Operator uses.
var DefaultLimits = Limits{
	Pending:  5 * time.Minute,
	NotReady: 5 * time.Minute,
}

// waitingReasons are the container waiting reasons of a pod that will not
// start without a change of its spec (or of something it refers to).
var waitingReasons = map[string]bool{
	"CrashLoopBackOff":           true,
	"ImagePullBackOff":           true,
	"ErrImagePull":               true,
	"InvalidImageName":           true,
	"CreateContainerConfigError": true,
	"CreateContainerError":       true,
	"RunContainerError":          true,
	"ErrImageNeverPull":          true,
}

// Unstartable reports whether a pod cannot start on its current revision,
// and why. Such a pod is replaced at once, even when the tenant is not
// healthy, so that a fixed spec can repair a broken one:
//   - a container or init container waits for a reason in waitingReasons;
//   - the pod has been Pending longer than limits.Pending;
//   - the pod runs (another container started), but the MinIO container has
//     never started, for longer than limits.NotReady since the pod was
//     created;
//   - the MinIO container runs, but the pod has not been Ready since that
//     run started, for longer than limits.NotReady.
//
// A pod that was Ready during its current run and lost readiness later (a
// lost quorum, say) is not unstartable.
func Unstartable(pod *corev1.Pod, limits Limits, now time.Time) (bool, string) {
	if pod.DeletionTimestamp != nil {
		return false, ""
	}
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, status := range statuses {
			if w := status.State.Waiting; w != nil && waitingReasons[w.Reason] {
				return true, fmt.Sprintf("container %s: %s", status.Name, w.Reason)
			}
		}
	}
	switch pod.Status.Phase {
	case corev1.PodPending:
		if now.Sub(pod.CreationTimestamp.Time) > limits.Pending {
			return true, fmt.Sprintf("Pending for more than %s", limits.Pending)
		}
	case corev1.PodRunning:
		if minioNeverStarted(pod) {
			if now.Sub(pod.CreationTimestamp.Time) > limits.NotReady {
				return true, fmt.Sprintf("container %s not started for more than %s", miniov2.MinIOServerName, limits.NotReady)
			}
			return false, ""
		}
		started := minioStartedAt(pod)
		if started.IsZero() || now.Sub(started) <= limits.NotReady {
			return false, ""
		}
		ready := podCondition(pod, corev1.PodReady)
		if ready == nil || ready.Status == corev1.ConditionTrue {
			return false, ""
		}
		// Ready went False before the current run started, or never
		// changed: not Ready at any time during this run.
		if !ready.LastTransitionTime.Time.After(started) {
			return true, fmt.Sprintf("not Ready for more than %s since the server started", limits.NotReady)
		}
	}
	return false, ""
}

// minioNeverStarted reports whether the MinIO container of the pod has not
// run once: no run now, none ended, no restart. A container that crashes
// and restarts is not here; its back-off is in waitingReasons.
func minioNeverStarted(pod *corev1.Pod) bool {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == miniov2.MinIOServerName {
			return status.State.Running == nil && status.State.Terminated == nil &&
				status.LastTerminationState.Terminated == nil && status.RestartCount == 0
		}
	}
	return true
}

func minioStartedAt(pod *corev1.Pod) time.Time {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == miniov2.MinIOServerName && status.State.Running != nil {
			return status.State.Running.StartedAt.Time
		}
	}
	return time.Time{}
}

func podCondition(pod *corev1.Pod, conditionType corev1.PodConditionType) *corev1.PodCondition {
	for i := range pod.Status.Conditions {
		if pod.Status.Conditions[i].Type == conditionType {
			return &pod.Status.Conditions[i]
		}
	}
	return nil
}
