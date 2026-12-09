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

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// Blocker names a precondition that holds back a voluntary restart. The
// values go into the tenant status: fixed codes, never values or free text
// from a server.
type Blocker string

const (
	// BlockerTenantNotHealthy - the tenant's health is not green.
	BlockerTenantNotHealthy Blocker = "TenantNotHealthy"
	// BlockerKESNotReady - the KES StatefulSet is not updated and Ready:
	// MinIO exits at start-up when the KMS does not answer.
	BlockerKESNotReady Blocker = "KESNotReady"
	// BlockerOrderedReadyWithProbe - a pool StatefulSet is OrderedReady and
	// the MinIO container has a readiness or startup probe: a pod that needs
	// quorum to become Ready blocks the next pod for ever when all servers
	// restart. The pool needs podManagementPolicy Parallel (fork note 20).
	BlockerOrderedReadyWithProbe Blocker = "OrderedReadyWithProbe"
)

// Preconditions are what a restart depends on, gathered by the caller.
type Preconditions struct {
	// Class is the class of the pending change.
	Class Class
	// Health is the tenant's health status.
	Health miniov2.HealthStatus
	// Expanding says that a pool was added and its servers wait for the
	// others to restart with the new arguments: the tenant is not healthy
	// until that restart is done, so its health does not hold it back.
	Expanding bool
	// KES is the tenant's KES StatefulSet, nil for a tenant without KES.
	KES *appsv1.StatefulSet
	// Pools are the tenant's pool StatefulSets as they are live.
	Pools []*appsv1.StatefulSet
	// Desired are the pod templates the change writes, by StatefulSet name.
	// The check runs before they are written, and a probe the change adds
	// blocks as much as one the pool already has.
	Desired map[string]*corev1.PodTemplateSpec
}

// Check returns the preconditions that hold back a voluntary restart, with
// a detail for each; none means the restart may go on. Pods that cannot
// start on their current revision (Unstartable) are replaced regardless.
func (p Preconditions) Check() map[Blocker]string {
	blockers := map[Blocker]string{}
	if p.Class == ClassNone || p.Class == ClassMetadata {
		// Nothing restarts.
		return blockers
	}
	// A red tenant serves nothing: a restart of all its servers at once
	// cannot take more from it, and the change may be what it needs (fork
	// note 30). A yellow one still serves, and waits.
	downAnyway := p.Class >= ClassServersImage && p.Health == miniov2.HealthStatusRed
	if p.Health != miniov2.HealthStatusGreen && !p.Expanding && !downAnyway {
		blockers[BlockerTenantNotHealthy] = fmt.Sprintf("health is %q", p.Health)
	}
	if p.KES != nil && !StatefulSetSettled(p.KES) {
		blockers[BlockerKESNotReady] = fmt.Sprintf("StatefulSet %s is not updated and Ready", p.KES.Name)
	}
	if p.Class >= ClassServersImage {
		for _, pool := range p.Pools {
			if pool.Spec.PodManagementPolicy != appsv1.OrderedReadyPodManagement {
				continue
			}
			if minioHasReadinessGate(&pool.Spec.Template) || minioHasReadinessGate(p.Desired[pool.Name]) {
				blockers[BlockerOrderedReadyWithProbe] = fmt.Sprintf("StatefulSet %s is OrderedReady and the MinIO container has a readiness or startup probe", pool.Name)
				break
			}
		}
	}
	return blockers
}

// StatefulSetSettled reports whether the StatefulSet controller has seen the
// StatefulSet's latest spec and every replica is updated and Ready. A
// StatefulSet scaled to zero serves nothing and is not settled.
func StatefulSetSettled(ss *appsv1.StatefulSet) bool {
	replicas := int32(1)
	if ss.Spec.Replicas != nil {
		replicas = *ss.Spec.Replicas
	}
	return replicas > 0 &&
		ss.Status.ObservedGeneration == ss.Generation &&
		ss.Status.UpdatedReplicas == replicas &&
		ss.Status.ReadyReplicas == replicas
}

func minioHasReadinessGate(template *corev1.PodTemplateSpec) bool {
	if template == nil {
		return false
	}
	c := container(template.Spec.Containers, miniov2.MinIOServerName)
	return c != nil && (c.ReadinessProbe != nil || c.StartupProbe != nil)
}
