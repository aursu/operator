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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// PodRevision returns the name of the ControllerRevision a StatefulSet pod
// was created from, or "" when the pod has none.
func PodRevision(pod *corev1.Pod) string {
	return pod.Labels[appsv1.ControllerRevisionHashLabelKey]
}

// TemplateFromRevision returns the pod template a StatefulSet
// ControllerRevision records. The StatefulSet controller stores it as a
// patch, {"spec":{"template":{...,"$patch":"replace"}}}, with the template as
// the API server stored it, defaults included.
func TemplateFromRevision(revision *appsv1.ControllerRevision) (*corev1.PodTemplateSpec, error) {
	if revision.Data.Raw == nil {
		return nil, fmt.Errorf("ControllerRevision %s/%s has no data", revision.Namespace, revision.Name)
	}
	var patch struct {
		Spec struct {
			Template *corev1.PodTemplateSpec `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(revision.Data.Raw, &patch); err != nil {
		return nil, fmt.Errorf("ControllerRevision %s/%s: %w", revision.Namespace, revision.Name, err)
	}
	if patch.Spec.Template == nil {
		return nil, fmt.Errorf("ControllerRevision %s/%s holds no pod template", revision.Namespace, revision.Name)
	}
	return patch.Spec.Template, nil
}

// RevisionMatches reports whether the ControllerRevision revision records
// the desired pod template, after defaulting. A pod is labeled with a
// pool's update revision without being re-created (an in-place patch, a
// metadata patch) only when it does: a StatefulSet whose controller has not
// caught up yet must not have its older revision stamped on a pod.
func RevisionMatches(revision *appsv1.ControllerRevision, desired *corev1.PodTemplateSpec) (bool, error) {
	template, err := TemplateFromRevision(revision)
	if err != nil {
		return false, err
	}
	return Classify(template, desired) == ClassNone, nil
}

// TargetHash returns the hash of the desired pod templates of all pools of a
// tenant, keyed by StatefulSet name. It is the target of a restart: recorded
// on the tenant status and on each pool StatefulSet, so that a restart is
// only ever triggered by a change the Operator recorded, and an Operator
// restart resumes towards the same target.
func TargetHash(templates map[string]*corev1.PodTemplateSpec) (string, error) {
	if len(templates) == 0 {
		return "", errors.New("no pod templates to hash")
	}
	names := make([]string, 0, len(templates))
	for name := range templates {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		// encoding/json writes map keys sorted, so the encoding of a
		// template is stable.
		raw, err := json.Marshal(templates[name])
		if err != nil {
			return "", fmt.Errorf("pod template of %s: %w", name, err)
		}
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(raw))
		h.Write(raw)
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// DesiredStatefulSet returns the StatefulSet as the API server would store
// it after an update with ss: a server-side dry-run, so the pod template
// carries the API server's defaults and admission's changes and can be
// compared with a ControllerRevision. Nothing is written. ss must carry the
// live resourceVersion.
func DesiredStatefulSet(ctx context.Context, client kubernetes.Interface, ss *appsv1.StatefulSet) (*appsv1.StatefulSet, error) {
	return client.AppsV1().StatefulSets(ss.Namespace).Update(ctx, ss, metav1.UpdateOptions{
		DryRun: []string{metav1.DryRunAll},
	})
}
