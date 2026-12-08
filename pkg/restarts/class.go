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

// Package restarts holds the parts of Operator-driven restarts that need no
// cluster: how a pod template change is classified, how a pod's own revision
// is read, when a restart may start, and which deletions are still in flight
// (fork note 22).
package restarts

import (
	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
)

// Class says how the pods of a tenant get a change of their template. A
// larger value is a stronger class.
type Class int

const (
	// ClassNone means the templates are equal after defaulting.
	ClassNone Class = iota
	// ClassMetadata means only pod labels and annotations differ: they are
	// patched on the live pods, nothing restarts.
	ClassMetadata
	// ClassSidecar means only the images of the Operator's sidecar and init
	// container differ: MinIO keeps running.
	ClassSidecar
	// ClassTemplate means something MinIO does not compare between servers
	// differs (resources, probes, scheduling, volumes, ...): one pod first as
	// a canary, then the others one at a time.
	ClassTemplate
	// ClassServersImage means the image of the MinIO container differs and
	// nothing else that needs a new pod: all servers at once.
	ClassServersImage
	// ClassServers means something MinIO compares between servers at
	// start-up differs (command line, environment, the configuration
	// volume), or the image together with a template change: every pod is
	// deleted at once.
	ClassServers
)

// String returns the name of the class as it is shown in the tenant status.
func (c Class) String() string {
	switch c {
	case ClassNone:
		return "None"
	case ClassMetadata:
		return "Metadata"
	case ClassSidecar:
		return "Sidecar"
	case ClassTemplate:
		return "Template"
	case ClassServersImage:
		return "ServersImage"
	case ClassServers:
		return "Servers"
	}
	return "Unknown"
}

// Combine returns the class that applies two changes together: the stronger
// one. An image change together with a template change needs new pods, so
// it becomes ClassServers; with a sidecar image or metadata it does not.
func Combine(a, b Class) Class {
	if a < b {
		a, b = b, a
	}
	if a == ClassServersImage && b == ClassTemplate {
		return ClassServers
	}
	return a
}

// configurationVolume is the pod volume that carries the configuration
// Secret into the pod (statefulsets.NewPool).
const configurationVolume = "configuration"

// operatorImageContainers are the containers that run the Operator's
// sidecar image (statefulsets.NewPool).
var operatorImageContainers = map[string]bool{
	"sidecar":            true,
	"validate-arguments": true,
}

// Classify returns the class of the change from the pod template from to the
// pod template to. Both must be as the API server stores them, with
// defaults: a server-side dry-run for the desired template, a
// ControllerRevision for a pod's own one. A nil from (the pod's revision is
// gone) is ClassServers: what the pod runs is unknown.
func Classify(from, to *corev1.PodTemplateSpec) Class {
	if from == nil || to == nil {
		return ClassServers
	}
	a := from.DeepCopy()
	b := to.DeepCopy()
	class := ClassNone

	if !equality.Semantic.DeepEqual(a.Labels, b.Labels) ||
		!equality.Semantic.DeepEqual(a.Annotations, b.Annotations) {
		class = Combine(class, ClassMetadata)
	}
	a.ObjectMeta = b.ObjectMeta

	// The MinIO container: image, command line and environment. A template
	// without it is as unknown as a missing one.
	ac, bc := container(a.Spec.Containers, miniov2.MinIOServerName), container(b.Spec.Containers, miniov2.MinIOServerName)
	if (ac == nil) != (bc == nil) {
		class = Combine(class, ClassServers)
	}
	if ac != nil && bc != nil {
		if ac.Image != bc.Image {
			class = Combine(class, ClassServersImage)
		}
		if !equality.Semantic.DeepEqual(ac.Command, bc.Command) ||
			!equality.Semantic.DeepEqual(ac.Args, bc.Args) ||
			!equality.Semantic.DeepEqual(ac.Env, bc.Env) ||
			!equality.Semantic.DeepEqual(ac.EnvFrom, bc.EnvFrom) {
			class = Combine(class, ClassServers)
		}
		ac.Image, ac.Command, ac.Args, ac.Env, ac.EnvFrom = bc.Image, bc.Command, bc.Args, bc.Env, bc.EnvFrom
	}

	// The configuration volume: another Secret is another configuration, and
	// so is a configuration added or removed (statefulsets.NewPool mounts
	// it only when the tenant has one).
	av, bv := volume(a.Spec.Volumes, configurationVolume), volume(b.Spec.Volumes, configurationVolume)
	if (av == nil) != (bv == nil) {
		class = Combine(class, ClassServers)
	}
	if av != nil && bv != nil {
		if !equality.Semantic.DeepEqual(av.VolumeSource, bv.VolumeSource) {
			class = Combine(class, ClassServers)
		}
		av.VolumeSource = bv.VolumeSource
	}

	// The Operator's own image in the sidecar and the init container.
	for name := range operatorImageContainers {
		ac := container(a.Spec.Containers, name)
		bc := container(b.Spec.Containers, name)
		if ac == nil || bc == nil {
			ac = container(a.Spec.InitContainers, name)
			bc = container(b.Spec.InitContainers, name)
		}
		if ac != nil && bc != nil {
			if ac.Image != bc.Image {
				class = Combine(class, ClassSidecar)
			}
			ac.Image = bc.Image
		}
	}

	// Whatever is left is a template change. Any other container or volume
	// that is only in one of the two templates lands here too.
	if !equality.Semantic.DeepEqual(a.Spec, b.Spec) {
		class = Combine(class, ClassTemplate)
	}
	return class
}

func container(containers []corev1.Container, name string) *corev1.Container {
	for i := range containers {
		if containers[i].Name == name {
			return &containers[i]
		}
	}
	return nil
}

func volume(volumes []corev1.Volume, name string) *corev1.Volume {
	for i := range volumes {
		if volumes[i].Name == name {
			return &volumes[i]
		}
	}
	return nil
}
