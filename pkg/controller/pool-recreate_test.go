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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"
)

func TestPoolRecreated(t *testing.T) {
	for state, want := range map[miniov2.PoolState]bool{
		miniov2.PoolInitialized: true,
		miniov2.PoolCreated:     false,
		miniov2.PoolNotCreated:  false,
		"":                      false,
	} {
		if got := poolRecreated(miniov2.PoolStatus{SSName: "t-pool-0", State: state}); got != want {
			t.Errorf("poolRecreated(%q) = %v, want %v", state, got, want)
		}
	}
}

func TestRecreatePoolStatefulSet(t *testing.T) {
	tenant := &miniov2.Tenant{
		TypeMeta:   metav1.TypeMeta{APIVersion: "minio.min.io/v2", Kind: "Tenant"},
		ObjectMeta: metav1.ObjectMeta{Name: "t", Namespace: "ns", UID: types.UID("tenant-uid")},
	}
	controller := true
	sts := func(policy appsv1.PodManagementPolicyType, owned, deleting bool) *appsv1.StatefulSet {
		ss := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "t-pool-0", Namespace: "ns", UID: types.UID("sts-uid")},
			Spec:       appsv1.StatefulSetSpec{PodManagementPolicy: policy},
		}
		if owned {
			ss.OwnerReferences = []metav1.OwnerReference{{
				APIVersion: "minio.min.io/v2", Kind: "Tenant", Name: "t", UID: tenant.UID, Controller: &controller,
			}}
		}
		if deleting {
			now := metav1.Now()
			ss.DeletionTimestamp = &now
		}
		return ss
	}

	tests := []struct {
		name       string
		existing   *appsv1.StatefulSet
		expected   appsv1.PodManagementPolicyType
		inCluster  bool // the StatefulSet exists in the API (false: already gone)
		wantResult bool
		wantDelete bool
		wantEvent  bool
	}{
		{"same policy: nothing", sts(appsv1.OrderedReadyPodManagement, true, false), appsv1.OrderedReadyPodManagement, true, false, false, false},
		{"OrderedReady -> Parallel: orphan delete", sts(appsv1.OrderedReadyPodManagement, true, false), appsv1.ParallelPodManagement, true, true, true, true},
		{"Parallel -> OrderedReady: orphan delete", sts(appsv1.ParallelPodManagement, true, false), appsv1.OrderedReadyPodManagement, true, true, true, true},
		{"not controlled by the tenant: left alone", sts(appsv1.OrderedReadyPodManagement, false, false), appsv1.ParallelPodManagement, true, false, false, false},
		{"already being deleted: wait", sts(appsv1.OrderedReadyPodManagement, true, true), appsv1.ParallelPodManagement, true, true, false, false},
		{"already gone: not an error", sts(appsv1.OrderedReadyPodManagement, true, false), appsv1.ParallelPodManagement, false, true, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			if tt.inCluster {
				client = fake.NewSimpleClientset(tt.existing.DeepCopy())
			}
			client.ClearActions()
			recorder := record.NewFakeRecorder(10)
			expected := &appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{PodManagementPolicy: tt.expected}}

			got, err := recreatePoolStatefulSet(context.Background(), client, recorder, tenant, tt.existing, expected)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.wantResult {
				t.Errorf("result = %v, want %v", got, tt.wantResult)
			}

			var deletes []k8stesting.DeleteActionImpl
			for _, a := range client.Actions() {
				if d, ok := a.(k8stesting.DeleteActionImpl); ok && a.GetResource().Resource == "statefulsets" {
					deletes = append(deletes, d)
				}
			}
			if (len(deletes) == 1) != tt.wantDelete || len(deletes) > 1 {
				t.Fatalf("delete calls = %d, want delete %v", len(deletes), tt.wantDelete)
			}
			if tt.wantDelete {
				opts := deletes[0].GetDeleteOptions()
				if opts.PropagationPolicy == nil || *opts.PropagationPolicy != metav1.DeletePropagationOrphan {
					t.Errorf("propagation = %v, want Orphan (the pods must stay)", opts.PropagationPolicy)
				}
				if opts.Preconditions == nil || opts.Preconditions.UID == nil || *opts.Preconditions.UID != tt.existing.UID {
					t.Errorf("preconditions = %+v, want the StatefulSet's UID", opts.Preconditions)
				}
				if tt.inCluster {
					if _, err := client.AppsV1().StatefulSets("ns").Get(context.Background(), "t-pool-0", metav1.GetOptions{}); err == nil {
						t.Errorf("the StatefulSet still exists")
					}
				}
			}

			select {
			case ev := <-recorder.Events:
				if !tt.wantEvent {
					t.Errorf("unexpected event %q", ev)
				} else if !strings.Contains(ev, "PoolStatefulSetRecreated") || !strings.Contains(ev, string(tt.expected)) {
					t.Errorf("event %q, want PoolStatefulSetRecreated naming %s", ev, tt.expected)
				}
			default:
				if tt.wantEvent {
					t.Errorf("no event")
				}
			}
		})
	}
}
