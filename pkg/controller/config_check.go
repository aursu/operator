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
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The configuration check before a restart of the classes ServersImage and
// Servers (fork note 54): the new MinIO binary runs once, in a pod made from
// the new template, with --check-config (aursu/minio note 131). It reads the
// configuration and the arguments a real start reads, starts no server, and
// says whether a real start would accept them.

const (
	// configCheckLabel marks the pod of a configuration check; its value is
	// the target it checks. The pod also carries prePullLabel, so the
	// pre-pull pods' clean-up removes it too (fork note 49), and no tenant
	// label, so Services, the health check and the budgets do not count it.
	configCheckLabel = "v1.min.io/config-check"

	// configCheckDeadline bounds the check pod, its init containers included.
	configCheckDeadline int64 = 120

	// configCheckUnsupported is what an image without --check-config prints
	// (minio/cli), with exit 1.
	configCheckUnsupported = "flag provided but not defined: -check-config"

	// configCheckRefusedPrefix starts the status message of a configuration
	// MinIO refused: such a target stays Failed until the Tenant changes, as
	// the same template gives the same answer.
	configCheckRefusedPrefix = "MinIO refuses the configuration of the new pod template: "
)

// configCheckResult is what the check pods of a target say.
type configCheckResult int

const (
	configCheckValid configCheckResult = iota
	// the image has no --check-config: applied unchecked
	configCheckSkipped
	configCheckPending
	// the check did not run: failed, timed out, or never started
	configCheckNotRun
	configCheckRefused
)

// configCheckOutput is the line --check-config writes last.
type configCheckOutput struct {
	Check    string `json:"check"`
	Result   string `json:"result"`
	Findings []struct {
		Subsystem string   `json:"subsystem"`
		Keys      []string `json:"keys"`
		Effect    string   `json:"effect"`
	} `json:"findings"`
	Truncated bool `json:"truncated"`
}

// configCheckName is what a finding may carry: names of variables, flags or
// subsystems. Anything else is left out, so a value can never reach the
// status, whatever the image prints.
var configCheckName = regexp.MustCompile(`^[-A-Za-z0-9_.]{1,128}$`)

// configCheckPodName names the check pod of a pool.
func configCheckPodName(ss *appsv1.StatefulSet) string {
	return ss.Name + "-config-check"
}

// configCheckPod is the pod that runs the new template's MinIO with
// --check-config on node: the init containers, so that config.env is where a
// server finds it; the minio container alone, without probes; the drives as
// empty directories (the check only parses their paths); the certificates as
// in the template, so TLS is checked as at a real start.
func configCheckPod(tenant *miniov2.Tenant, ss *appsv1.StatefulSet, target, node string) *corev1.Pod {
	spec := ss.Spec.Template.Spec.DeepCopy()
	var server *corev1.Container
	for i := range spec.Containers {
		if spec.Containers[i].Name == miniov2.MinIOServerName {
			server = &spec.Containers[i]
		}
	}
	if server == nil {
		return nil
	}
	server.Args = append(server.Args, "--check-config")
	server.LivenessProbe, server.ReadinessProbe, server.StartupProbe = nil, nil, nil
	server.Lifecycle = nil
	server.Ports = nil
	server.TerminationMessagePolicy = corev1.TerminationMessageFallbackToLogsOnError
	small := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("100m"),
		corev1.ResourceMemory: resource.MustParse("256Mi"),
	}
	server.Resources = corev1.ResourceRequirements{Requests: small, Limits: small}
	spec.Containers = []corev1.Container{*server}
	for _, claim := range ss.Spec.VolumeClaimTemplates {
		spec.Volumes = append(spec.Volumes, corev1.Volume{
			Name:         claim.Name,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
	}
	deadline := configCheckDeadline
	spec.RestartPolicy = corev1.RestartPolicyNever
	spec.ActiveDeadlineSeconds = &deadline
	// placed by the Operator on a node that runs the pool's servers: the
	// image is there after the pre-pull
	spec.NodeName = node
	spec.Affinity, spec.NodeSelector, spec.TopologySpreadConstraints = nil, nil, nil
	spec.Tolerations = []corev1.Toleration{{Operator: corev1.TolerationOpExists}}
	// the mode resolves no endpoints, so the pod needs no name of a server
	spec.Hostname, spec.Subdomain = "", ""
	spec.AutomountServiceAccountToken = new(bool)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configCheckPodName(ss),
			Namespace: ss.Namespace,
			Labels: map[string]string{
				prePullLabel:     tenant.Name,
				configCheckLabel: target,
			},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(tenant, schema.GroupVersionKind{
				Group:   miniov2.SchemeGroupVersion.Group,
				Version: miniov2.SchemeGroupVersion.Version,
				Kind:    miniov2.MinIOCRDResourceKind,
			})},
		},
		Spec: *spec,
	}
}

// configCheckNode is a node that runs a pod of the pool, empty when none
// does (the scheduler then places the check pod).
func configCheckNode(view *restartView, name string) string {
	for _, s := range view.states {
		if ss := statefulSetOf(view, s.Pod); ss != nil && ss.Name == name && s.Pod.Spec.NodeName != "" {
			return s.Pod.Spec.NodeName
		}
	}
	return ""
}

// configCheck runs the check of the target in one pod per pool and says
// what they found; the message names what MinIO refuses, by name only.
// A pod that does not exist yet is created; one of another target is
// deleted first.
func (c *Controller) configCheck(ctx context.Context, tenant *miniov2.Tenant, view *restartView) (configCheckResult, string, error) {
	pods := c.kubeClientSet.CoreV1().Pods(tenant.Namespace)
	worst, messages := configCheckValid, map[configCheckResult][]string{}
	for _, name := range sortedNames(view.desired) {
		ss := view.desired[name]
		pod, err := pods.Get(ctx, configCheckPodName(ss), metav1.GetOptions{})
		switch {
		case k8serrors.IsNotFound(err):
			want := configCheckPod(tenant, ss, view.target, configCheckNode(view, name))
			if want == nil {
				return configCheckNotRun, fmt.Sprintf("pool StatefulSet %s has no %s container", name, miniov2.MinIOServerName), nil
			}
			if _, err := pods.Create(ctx, want, metav1.CreateOptions{}); err != nil && !k8serrors.IsAlreadyExists(err) {
				return 0, "", err
			}
			worst = max(worst, configCheckPending)
			continue
		case err != nil:
			return 0, "", err
		}
		if pod.DeletionTimestamp != nil {
			worst = max(worst, configCheckPending)
			continue
		}
		if pod.Labels[configCheckLabel] != view.target {
			if err := pods.Delete(ctx, pod.Name, metav1.DeleteOptions{}); err != nil && !k8serrors.IsNotFound(err) {
				return 0, "", err
			}
			worst = max(worst, configCheckPending)
			continue
		}
		result, message := configCheckOf(pod)
		// the pools share the configuration: one finding is named once
		if message != "" && !slices.Contains(messages[result], message) {
			messages[result] = append(messages[result], message)
		}
		worst = max(worst, result)
	}
	return worst, strings.Join(messages[worst], "; "), nil
}

// configCheckOf reads the result of a check pod from its status: the exit
// code of the minio container and, for a refusal, the JSON line the kubelet
// copied into its termination message. Of a check that did not run nothing
// of the log is passed on: a log line can quote a value.
func configCheckOf(pod *corev1.Pod) (configCheckResult, string) {
	for _, s := range pod.Status.ContainerStatuses {
		if s.Name != miniov2.MinIOServerName || s.State.Terminated == nil {
			continue
		}
		t := s.State.Terminated
		switch t.ExitCode {
		case 0:
			return configCheckValid, ""
		case 2:
			if findings, ok := configCheckFindings(t.Message); ok {
				return configCheckRefused, findings
			}
		case 1:
			if strings.Contains(t.Message, configCheckUnsupported) {
				return configCheckSkipped, ""
			}
		}
		return configCheckNotRun, fmt.Sprintf("the check in pod %s ended with exit code %d", pod.Name, t.ExitCode)
	}
	switch pod.Status.Phase {
	case corev1.PodFailed, corev1.PodSucceeded:
		reason := pod.Status.Reason
		if reason == "" {
			reason = string(pod.Status.Phase)
		}
		return configCheckNotRun, fmt.Sprintf("pod %s ended without a result (%s)", pod.Name, reason)
	}
	return configCheckPending, ""
}

// configCheckFindings reads the last JSON line of the check from message and
// lists its findings, names only: "storage_class: MINIO_STORAGE_CLASS_STANDARD
// (fatal)".
func configCheckFindings(message string) (string, bool) {
	lines := strings.Split(strings.TrimSpace(message), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var out configCheckOutput
		if err := json.Unmarshal([]byte(line), &out); err != nil || out.Check != "config" || out.Result != "invalid" {
			return "", false
		}
		var parts []string
		for _, f := range out.Findings {
			var keys []string
			for _, k := range f.Keys {
				if configCheckName.MatchString(k) {
					keys = append(keys, k)
				}
			}
			part := strings.Join(keys, ", ")
			if configCheckName.MatchString(f.Subsystem) {
				part = f.Subsystem + ": " + part
			}
			if configCheckName.MatchString(f.Effect) {
				part += " (" + f.Effect + ")"
			}
			parts = append(parts, part)
		}
		if out.Truncated {
			parts = append(parts, "and more")
		}
		if len(parts) == 0 {
			parts = []string{"no finding named"}
		}
		return strings.Join(parts, "; "), true
	}
	return "", false
}

// configCheckRunning is the status message while the check runs.
const configCheckRunning = "Checking the configuration of the new pod template with its MinIO binary"

// checkConfiguration runs the configuration check of the target before its
// templates are written, and returns a requeue while the restart must wait or
// has failed; zero lets the caller write the templates. The phase Validating
// is written first, so the write removes the pre-pull pods and any check pod
// of an earlier round (fork note 49).
func (c *Controller) checkConfiguration(ctx context.Context, tenant *miniov2.Tenant, view *restartView, validating bool) (time.Duration, error) {
	if !validating {
		if _, err := c.setRestartStatus(ctx, tenant, view, miniov2.RestartPhaseValidating, nil, configCheckRunning); err != nil {
			return 0, err
		}
	}
	result, message, err := c.configCheck(ctx, tenant, view)
	if k8serrors.IsForbidden(err) {
		return c.restartFailed(ctx, tenant, view, "RestartConfigurationCheckRefused",
			fmt.Sprintf("The pod that checks the configuration of the new pod template is not accepted: %v", err))
	}
	if err != nil {
		return 0, err
	}
	switch result {
	case configCheckPending:
		return restartProgressRequeue, nil
	case configCheckRefused:
		return c.restartFailed(ctx, tenant, view, "RestartConfigurationInvalid", configCheckRefusedPrefix+message)
	case configCheckNotRun:
		return c.restartFailed(ctx, tenant, view, "RestartConfigurationCheckFailed",
			"The configuration check of the new pod template did not run: "+message)
	case configCheckSkipped:
		c.recorder.Event(tenant, corev1.EventTypeWarning, "RestartConfigurationNotChecked",
			fmt.Sprintf("The MinIO image of the target %s has no configuration check (--check-config): the configuration is applied unchecked", view.target))
	}
	return 0, nil
}
