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

	miniov1 "github.com/minio/operator/pkg/apis/minio.min.io/v1"
	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"
)

// A pool added to the spec gets its status entry appended at the end: the entry is
// found by the StatefulSet's name, not by the pool's index in the spec.
func TestPoolStatusOf(t *testing.T) {
	tenant := &miniov2.Tenant{Status: miniov2.TenantStatus{Pools: []miniov2.PoolStatus{
		{SSName: "t-pool-a", State: miniov2.PoolInitialized},
		{SSName: "t-pool-b", State: miniov2.PoolInitialized},
		{SSName: "t-pool-c", State: miniov2.PoolNotCreated}, // inserted between a and b in the spec
	}}}
	if got := poolStatusOf(tenant, "t-pool-c"); got == nil || got.State != miniov2.PoolNotCreated {
		t.Errorf("t-pool-c: %+v, want its own entry (PoolNotCreated)", got)
	}
	if poolRecreated(poolStatusOf(tenant, "t-pool-c")) {
		t.Errorf("a new pool inserted mid-list is taken for a re-created one: no restart for an expansion")
	}
	if !poolRecreated(poolStatusOf(tenant, "t-pool-b")) {
		t.Errorf("t-pool-b is initialized: its StatefulSet missing means a re-creation")
	}
	if got := poolStatusOf(tenant, "t-pool-x"); got != nil {
		t.Errorf("unknown pool: %+v, want nil", got)
	}
	if poolRecreated(nil) {
		t.Errorf("no status entry is not a re-creation")
	}
	// the pointer is into the tenant: a state set through it is the tenant's
	poolStatusOf(tenant, "t-pool-c").State = miniov2.PoolCreated
	if tenant.Status.Pools[2].State != miniov2.PoolCreated {
		t.Errorf("state not written into the tenant's status")
	}
}

func TestPoolRecreated(t *testing.T) {
	for state, want := range map[miniov2.PoolState]bool{
		miniov2.PoolInitialized: true,
		miniov2.PoolCreated:     false,
		miniov2.PoolNotCreated:  false,
		"":                      false,
	} {
		if got := poolRecreated(&miniov2.PoolStatus{SSName: "t-pool-0", State: state}); got != want {
			t.Errorf("state %q: poolRecreated = %v, want %v", state, got, want)
		}
	}
}

func TestStatefulSetRecreateBlocker(t *testing.T) {
	replicas := func(n int32) *int32 { return &n }
	sts := func(n int32, labels map[string]string) *appsv1.StatefulSet {
		ss := &appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{Replicas: replicas(n)}}
		ss.Spec.Template.Labels = labels
		return ss
	}
	plain := map[string]string{miniov2.TenantLabel: "t", miniov2.PoolLabel: "pool-0"}
	zoned := map[string]string{miniov2.TenantLabel: "t", miniov2.PoolLabel: "pool-0", miniov1.ZoneLabel: "zone-0"}
	tests := []struct {
		name               string
		existing, expected *appsv1.StatefulSet
		blocked            bool
	}{
		{"same replicas, no legacy label", sts(4, plain), sts(4, plain), false},
		{"server count changed in the Tenant", sts(4, plain), sts(6, plain), true},
		{"legacy zone label on the pods", sts(4, zoned), sts(4, plain), true},
		{"no replicas on the live object", &appsv1.StatefulSet{}, sts(4, plain), true},
	}
	for _, tt := range tests {
		if got := statefulSetRecreateBlocker(tt.existing, tt.expected); (got != "") != tt.blocked {
			t.Errorf("%s: blocker %q, want blocked %v", tt.name, got, tt.blocked)
		}
	}
}

func TestRecreateStatefulSetForPolicy(t *testing.T) {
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
	const (
		ordered  = appsv1.OrderedReadyPodManagement
		parallel = appsv1.ParallelPodManagement
	)

	tests := []struct {
		name       string
		existing   *appsv1.StatefulSet
		policy     appsv1.PodManagementPolicyType
		settled    bool
		blocker    string
		inCluster  bool // the StatefulSet exists in the API (false: already gone)
		wantResult bool
		wantDelete bool
		wantEvent  string // reason, "" for none
	}{
		{"same policy: nothing", sts(ordered, true, false), ordered, true, "", true, false, false, ""},
		{"OrderedReady -> Parallel, spec settled: orphan delete", sts(ordered, true, false), parallel, true, "", true, true, true, "StatefulSetRecreated"},
		{"Parallel -> OrderedReady, spec settled: orphan delete", sts(parallel, true, false), ordered, true, "", true, true, true, "StatefulSetRecreated"},
		{"template just updated (a new image): wait for the next sync", sts(ordered, true, false), parallel, false, "", true, false, false, ""},
		{"blocked (server count): kept, warning", sts(ordered, true, false), parallel, true, "its server count differs", true, false, false, "StatefulSetNotRecreated"},
		{"not controlled by the tenant: left alone", sts(ordered, false, false), parallel, true, "", true, false, false, ""},
		{"already being deleted: wait", sts(ordered, true, true), parallel, true, "", true, true, false, ""},
		{"already gone: wait for the create, no event", sts(ordered, true, false), parallel, true, "", false, true, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			if tt.inCluster {
				client = fake.NewSimpleClientset(tt.existing.DeepCopy())
			}
			client.ClearActions()
			recorder := record.NewFakeRecorder(10)

			got, err := recreateStatefulSetForPolicy(context.Background(), client, recorder, tenant, tt.existing, tt.policy, tt.settled, tt.blocker)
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
				if tt.wantEvent == "" {
					t.Errorf("unexpected event %q", ev)
				} else if !strings.Contains(ev, tt.wantEvent) || !strings.Contains(ev, string(tt.policy)) {
					t.Errorf("event %q, want %s naming %s", ev, tt.wantEvent, tt.policy)
				}
			default:
				if tt.wantEvent != "" {
					t.Errorf("no event, want %s", tt.wantEvent)
				}
			}
		})
	}
}

// recreatedTemplate takes the newest revision the deleted StatefulSet left
// behind (fork note 61): one orphaned or still controlled by a StatefulSet of
// the same name, of the pool's selector; never another StatefulSet's.
func TestRecreatedTemplate(t *testing.T) {
	a := benchTemplate("minio:v1", "/tmp/a")
	b := benchTemplate("minio:v1", "/tmp/b")
	other := benchTemplate("minio:v9", "/tmp/z")
	ss := benchLive(t, b, 2)
	ss.UID = "uid-new"
	deleted := restartSS(benchSS, "minio:v1")
	deleted.UID = "uid-deleted"
	stranger := restartSS(benchSS+"-x", "minio:v9")

	revision := func(name string, number int64, tmpl corev1.PodTemplateSpec, owner *appsv1.StatefulSet, pool string) runtime.Object {
		r := benchRevision(t, ss, name, tmpl)
		r.Revision = number
		r.OwnerReferences = nil
		if owner != nil {
			r.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(owner, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))}
		}
		r.Labels = map[string]string{"v1.min.io/tenant": "t1", "v1.min.io/pool": pool}
		return r
	}
	tests := []struct {
		name      string
		revisions []runtime.Object
		want      *corev1.PodTemplateSpec
		wantErr   bool
	}{
		{name: "no revision", want: nil},
		{name: "only another pool's", revisions: []runtime.Object{revision("t1-pool-1-a", 4, other, nil, "pool-1")}, want: nil},
		{
			name: "the newest of the deleted StatefulSet",
			revisions: []runtime.Object{
				revision("t1-pool-0-a", 1, a, nil, "pool-0"),
				revision("t1-pool-0-b", 3, b, deleted, "pool-0"),
				revision("t1-pool-0-x-c", 9, other, stranger, "pool-0"),
				revision("t1-pool-1-d", 7, other, nil, "pool-1"),
			},
			want: &b,
		},
		{
			name: "orphaned, the older one renumbered newest",
			revisions: []runtime.Object{
				revision("t1-pool-0-a", 4, a, nil, "pool-0"),
				revision("t1-pool-0-b", 3, b, nil, "pool-0"),
			},
			want: &a,
		},
		{
			name: "the newest holds no template",
			revisions: []runtime.Object{func() runtime.Object {
				r := revision("t1-pool-0-a", 2, a, nil, "pool-0").(*appsv1.ControllerRevision)
				r.Data.Raw = []byte(`{"spec":{}}`)
				return r
			}()},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kube := fake.NewSimpleClientset(tt.revisions...)
			got, err := recreatedTemplate(context.Background(), kube, ss)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error %v, want an error: %v", err, tt.wantErr)
			}
			switch {
			case tt.want == nil && got != nil:
				t.Fatalf("got a template (image %s), want none", got.Spec.Containers[0].Image)
			case tt.want != nil && (got == nil || !equality.Semantic.DeepEqual(*got, *tt.want)):
				t.Fatalf("got %v, want the template with %v", got, tt.want.Spec.Containers[0].Env)
			}
		})
	}
}
