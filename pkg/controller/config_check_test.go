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
	"strings"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// The configuration check pod (fork note 54).

func TestConfigCheckOf(t *testing.T) {
	ended := func(exit int32, message string) *corev1.Pod {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "t1-pool-0-config-check"}}
		endConfigCheck(pod, exit, message)
		return pod
	}
	refusal := `{"check":"config","result":"invalid","findings":[{"subsystem":"storage_class","keys":["MINIO_STORAGE_CLASS_STANDARD"],"effect":"fatal"},{"subsystem":"","keys":["--address"],"effect":"fatal"}]}`
	cases := []struct {
		name    string
		pod     *corev1.Pod
		want    configCheckResult
		message string
	}{
		{"not started", &corev1.Pod{}, configCheckPending, ""},
		{"running", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}, configCheckPending, ""},
		{"valid", ended(0, ""), configCheckValid, ""},
		{
			"refused, the line after the logs", ended(2, "INFO: reading the configuration\n"+refusal+"\n"), configCheckRefused,
			"storage_class: MINIO_STORAGE_CLASS_STANDARD (fatal); --address (fatal)",
		},
		{
			"refused, truncated", ended(2, `{"check":"config","result":"invalid","findings":[{"subsystem":"api","keys":["MINIO_API_REQUESTS_MAX"],"effect":"ignored"}],"truncated":true}`),
			configCheckRefused, "api: MINIO_API_REQUESTS_MAX (ignored); and more",
		},
		{
			"refused, a value in a key is left out", ended(2, `{"check":"config","result":"invalid","findings":[{"subsystem":"domain","keys":["MINIO_DOMAIN","value with spaces"],"effect":"fatal"}]}`),
			configCheckRefused, "domain: MINIO_DOMAIN (fatal)",
		},
		{"exit 2 without the line", ended(2, "panic: something"), configCheckNotRun, ""},
		{"an image without the check", ended(1, "Incorrect Usage: flag provided but not defined: -check-config\n"), configCheckSkipped, ""},
		{"exit 1 of a check that failed", ended(1, "Unable to parse MINIO_DOMAIN: Unknown value `hunter2`"), configCheckNotRun, ""},
		{"timed out", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "DeadlineExceeded"}}, configCheckNotRun, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, message := configCheckOf(tc.pod)
			if got != tc.want {
				t.Fatalf("result %d, want %d (message %q)", got, tc.want, message)
			}
			if tc.message != "" && message != tc.message {
				t.Errorf("message %q, want %q", message, tc.message)
			}
			if strings.Contains(message, "hunter2") || strings.Contains(message, "spaces") {
				t.Errorf("message %q carries a value", message)
			}
		})
	}
}

func TestConfigCheckPod(t *testing.T) {
	tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", UID: "uid-t1"}}
	ss := restartSS("t1-pool-0", "minio:v2")
	ss.Namespace = "ns"
	ss.Spec.Template.ObjectMeta.Labels = map[string]string{miniov2.TenantLabel: "t1"}
	ss.Spec.Template.Spec.InitContainers = []corev1.Container{{Name: "validate-arguments", Image: "sidecar:v1"}}
	ss.Spec.Template.Spec.Containers = []corev1.Container{
		{
			Name: miniov2.MinIOServerName, Image: "minio:v2", Args: []string{"server", "--certs-dir", "/tmp/certs"},
			ReadinessProbe: &corev1.Probe{}, LivenessProbe: &corev1.Probe{},
			Ports: []corev1.ContainerPort{{ContainerPort: 9000}},
		},
		{Name: "sidecar", Image: "sidecar:v1"},
	}
	ss.Spec.Template.Spec.Hostname = "t1-pool-0-0"
	ss.Spec.Template.Spec.Affinity = &corev1.Affinity{}
	ss.Spec.VolumeClaimTemplates = []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data0"}}}

	pod := configCheckPod(tenant, ss, "0123456789abcdef", "node-a")
	if pod.Name != "t1-pool-0-config-check" || pod.Labels[configCheckLabel] != "0123456789abcdef" || pod.Labels[prePullLabel] != "t1" {
		t.Errorf("name %q, labels %v", pod.Name, pod.Labels)
	}
	if _, ok := pod.Labels[miniov2.TenantLabel]; ok {
		t.Error("the check pod carries the tenant label: Services and the health check would count it")
	}
	if len(pod.OwnerReferences) != 1 || pod.OwnerReferences[0].UID != "uid-t1" {
		t.Errorf("owners %v, want the Tenant", pod.OwnerReferences)
	}
	spec := pod.Spec
	if len(spec.Containers) != 1 || spec.Containers[0].Name != miniov2.MinIOServerName || len(spec.InitContainers) != 1 {
		t.Fatalf("containers %d (%s), init %d: want minio alone and the init container", len(spec.Containers), spec.Containers[0].Name, len(spec.InitContainers))
	}
	server := spec.Containers[0]
	if args := server.Args; args[len(args)-1] != "--check-config" {
		t.Errorf("args %v, want --check-config last", args)
	}
	if server.ReadinessProbe != nil || server.LivenessProbe != nil || len(server.Ports) != 0 {
		t.Error("the check container keeps probes or ports")
	}
	if server.TerminationMessagePolicy != corev1.TerminationMessageFallbackToLogsOnError {
		t.Errorf("termination message policy %q", server.TerminationMessagePolicy)
	}
	if spec.RestartPolicy != corev1.RestartPolicyNever || spec.ActiveDeadlineSeconds == nil || *spec.ActiveDeadlineSeconds != configCheckDeadline {
		t.Errorf("restart policy %q, deadline %v", spec.RestartPolicy, spec.ActiveDeadlineSeconds)
	}
	if spec.NodeName != "node-a" || spec.Hostname != "" || spec.Affinity != nil {
		t.Errorf("node %q, hostname %q, affinity %v", spec.NodeName, spec.Hostname, spec.Affinity)
	}
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
		t.Error("the check pod mounts a service account token")
	}
	found := false
	for _, v := range spec.Volumes {
		if v.Name == "data0" {
			found = v.EmptyDir != nil
		}
	}
	if !found {
		t.Error("the drive data0 is not an empty directory")
	}
	if ss.Spec.Template.Spec.Containers[0].ReadinessProbe == nil || len(ss.Spec.Template.Spec.Containers) != 2 {
		t.Error("the StatefulSet's template was changed")
	}
}

// A check pod left by another target is not read: it is deleted, and the
// check of this target waits for its own pod.
func TestConfigCheckPodOfAnotherTarget(t *testing.T) {
	tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", UID: "uid-t1"}}
	ss := restartSS("t1-pool-0", "minio:v2")
	stale := configCheckPod(tenant, ss, "aaaaaaaaaaaaaaaa", "node-a")
	endConfigCheck(stale, 0, "")
	kube := fake.NewSimpleClientset(stale)
	c := &Controller{kubeClientSet: kube}
	view := &restartView{target: "bbbbbbbbbbbbbbbb", desired: map[string]*appsv1.StatefulSet{ss.Name: ss}}
	result, _, err := c.configCheck(context.Background(), tenant, view)
	if err != nil {
		t.Fatal(err)
	}
	if result != configCheckPending {
		t.Errorf("result %d with the pod of another target, want pending", result)
	}
	if _, err := kube.CoreV1().Pods("ns").Get(context.Background(), stale.Name, metav1.GetOptions{}); !k8serrors.IsNotFound(err) {
		t.Errorf("the pod of the other target is still there: %v", err)
	}
}

// The pools share the configuration: a finding both check pods report is
// named once.
func TestConfigCheckFindingNamedOnce(t *testing.T) {
	tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", UID: "uid-t1"}}
	refusal := `{"check":"config","result":"invalid","findings":[{"subsystem":"api","keys":["MINIO_API_REQUESTS_MAX"],"effect":"ignored"}]}`
	view := &restartView{target: "bbbbbbbbbbbbbbbb", desired: map[string]*appsv1.StatefulSet{}}
	kube := fake.NewSimpleClientset()
	for _, name := range []string{"t1-pool-0", "t1-pool-1"} {
		ss := restartSS(name, "minio:v2")
		view.desired[name] = ss
		pod := configCheckPod(tenant, ss, view.target, "node-a")
		endConfigCheck(pod, 2, refusal)
		if err := kube.Tracker().Add(pod); err != nil {
			t.Fatal(err)
		}
	}
	c := &Controller{kubeClientSet: kube}
	result, message, err := c.configCheck(context.Background(), tenant, view)
	if err != nil {
		t.Fatal(err)
	}
	if result != configCheckRefused || message != "api: MINIO_API_REQUESTS_MAX (ignored)" {
		t.Errorf("result %d, message %q: want refused, the finding once", result, message)
	}
}
