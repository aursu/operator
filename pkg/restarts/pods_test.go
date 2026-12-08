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
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var now = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func podOn(name, revision string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Labels:            map[string]string{"controller-revision-hash": revision},
			CreationTimestamp: metav1.NewTime(now.Add(-time.Hour)),
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func TestClassifyPool(t *testing.T) {
	target := poolTemplate()
	target.Spec.Containers[0].Image = "minio:v2"
	old := poolTemplate()
	revisions := map[string]*appsv1.ControllerRevision{
		"rev-new": revisionOf(t, "rev-new", target),
		"rev-old": revisionOf(t, "rev-old", old),
	}
	pods := []*corev1.Pod{
		podOn("t1-pool-0-2", "rev-gone"),
		podOn("t1-pool-0-1", "rev-old"),
		podOn("t1-pool-0-0", "rev-new"),
		podOn("t1-pool-0-3", "rev-old"),
	}
	states, err := ClassifyPool(pods, revisions, target, DefaultLimits, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		pod   string
		class Class
	}{
		{"t1-pool-0-0", ClassNone},
		{"t1-pool-0-1", ClassServersImage},
		{"t1-pool-0-2", ClassServers},
		{"t1-pool-0-3", ClassServersImage},
	}
	if len(states) != len(want) {
		t.Fatalf("%d states, want %d", len(states), len(want))
	}
	for i, w := range want {
		if states[i].Pod.Name != w.pod || states[i].Class != w.class {
			t.Errorf("state %d = %s %s, want %s %s", i, states[i].Pod.Name, states[i].Class, w.pod, w.class)
		}
	}
	if got := TenantClass(states); got != ClassServers {
		t.Errorf("TenantClass() = %s, want Servers", got)
	}
	if got := TenantClass(states[:2]); got != ClassServersImage {
		t.Errorf("TenantClass(first two) = %s, want ServersImage", got)
	}
}

func TestClassifyPoolBadRevision(t *testing.T) {
	revisions := map[string]*appsv1.ControllerRevision{"rev-bad": {ObjectMeta: metav1.ObjectMeta{Name: "rev-bad"}}}
	if _, err := ClassifyPool([]*corev1.Pod{podOn("p", "rev-bad")}, revisions, poolTemplate(), DefaultLimits, now); err == nil {
		t.Error("no error for a revision without data")
	}
}

func TestUnstartable(t *testing.T) {
	started := now.Add(-10 * time.Minute)
	running := func(readyStatus corev1.ConditionStatus, transition time.Time) *corev1.Pod {
		p := podOn("p", "r")
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:  "minio",
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(started)}},
		}}
		p.Status.Conditions = []corev1.PodCondition{{
			Type: corev1.PodReady, Status: readyStatus, LastTransitionTime: metav1.NewTime(transition),
		}}
		return p
	}
	waiting := func(init bool, reason string) *corev1.Pod {
		p := podOn("p", "r")
		p.Status.Phase = corev1.PodPending
		p.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
		s := []corev1.ContainerStatus{{Name: "c", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}}}
		if init {
			p.Status.InitContainerStatuses = s
		} else {
			p.Status.ContainerStatuses = s
		}
		return p
	}
	pending := func(age time.Duration) *corev1.Pod {
		p := podOn("p", "r")
		p.Status.Phase = corev1.PodPending
		p.CreationTimestamp = metav1.NewTime(now.Add(-age))
		return p
	}
	// The sidecar runs, so the pod is Running; the MinIO container waits.
	minioWaiting := func(age time.Duration, reason string) *corev1.Pod {
		p := podOn("p", "r")
		p.CreationTimestamp = metav1.NewTime(now.Add(-age))
		p.Status.ContainerStatuses = []corev1.ContainerStatus{
			{Name: "minio", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}},
			{Name: "sidecar", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-age))}}},
		}
		return p
	}
	// The MinIO container exited once and is about to start again.
	minioRestarting := minioWaiting(time.Hour, "ContainerCreating")
	minioRestarting.Status.ContainerStatuses[0].RestartCount = 1
	minioRestarting.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{ExitCode: 137}
	deleting := running(corev1.ConditionFalse, started.Add(-time.Second))
	deleting.DeletionTimestamp = &metav1.Time{Time: now}
	recent := running(corev1.ConditionFalse, now.Add(-2*time.Minute))
	recent.Status.ContainerStatuses[0].State.Running.StartedAt = metav1.NewTime(now.Add(-2 * time.Minute))

	tests := []struct {
		name string
		pod  *corev1.Pod
		want bool
	}{
		{"crash loop", waiting(false, "CrashLoopBackOff"), true},
		{"image pull back-off", waiting(false, "ImagePullBackOff"), true},
		{"init config error", waiting(true, "CreateContainerConfigError"), true},
		{"container creating", waiting(false, "ContainerCreating"), false},
		{"image never pulled", waiting(false, "ErrImageNeverPull"), true},
		{"run container error", waiting(false, "RunContainerError"), true},
		{"running, minio not started briefly", minioWaiting(time.Minute, "ContainerCreating"), false},
		{"running, minio not started too long", minioWaiting(10*time.Minute, "ContainerCreating"), true},
		{"running, minio restarting", minioRestarting, false},
		{"pending briefly", pending(time.Minute), false},
		{"pending too long", pending(10 * time.Minute), true},
		{"ready", running(corev1.ConditionTrue, started.Add(time.Minute)), false},
		{"never ready since start", running(corev1.ConditionFalse, started.Add(-time.Second)), true},
		{"never ready, transition at start", running(corev1.ConditionFalse, started), true},
		{"ready during this run, lost later", running(corev1.ConditionFalse, started.Add(3*time.Minute)), false},
		{"started recently", recent, false},
		{"being deleted", deleting, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := Unstartable(tt.pod, DefaultLimits, now)
			if got != tt.want {
				t.Errorf("Unstartable() = %v (%s), want %v", got, reason, tt.want)
			}
			if got && reason == "" {
				t.Error("no reason")
			}
		})
	}
}
