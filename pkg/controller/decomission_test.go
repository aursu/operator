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
	"reflect"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	miniofake "github.com/minio/operator/pkg/client/clientset/versioned/fake"
	appsv1 "k8s.io/api/apps/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/record"
)

func twoPoolTenant() *miniov2.Tenant {
	return &miniov2.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", UID: "uid-t1"},
		Spec:       miniov2.TenantSpec{Pools: []miniov2.Pool{{Name: "pool-0", Servers: 4}}},
		Status: miniov2.TenantStatus{Pools: []miniov2.PoolStatus{
			{SSName: "t1-pool-0", State: miniov2.PoolInitialized},
			{SSName: "t1-pool-1", State: miniov2.PoolInitialized},
		}},
	}
}

// With Operator-driven restarts a pool removed from the spec is only
// reported: no in-process restart, no StatefulSet deleted, the status kept.
// syncRestarts restarts the remaining servers without it first (fork note
// 30).
func TestCheckForPoolDecommissionByOperator(t *testing.T) {
	tenant := twoPoolTenant()
	kube := fake.NewSimpleClientset(&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "t1-pool-1", Namespace: "ns"}})
	c := &Controller{kubeClientSet: kube, minioClientSet: miniofake.NewSimpleClientset(tenant.DeepCopy()), recorder: record.NewFakeRecorder(10)}
	got, removed, err := c.checkForPoolDecommission(context.Background(), "ns/t1", tenant, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(removed, []string{"t1-pool-1"}) {
		t.Errorf("removed %v, want t1-pool-1", removed)
	}
	if len(got.Status.Pools) != 2 {
		t.Errorf("status pools %v, want both kept until the restart", got.Status.Pools)
	}
	for _, a := range kube.Actions() {
		if a.GetVerb() != "get" && a.GetVerb() != "list" {
			t.Errorf("unexpected %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

// After the restart, removePools deletes the removed pools' StatefulSets
// and their status entries.
func TestRemovePools(t *testing.T) {
	tenant := twoPoolTenant()
	kube := fake.NewSimpleClientset(&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "t1-pool-1", Namespace: "ns"}})
	recorder := record.NewFakeRecorder(10)
	c := &Controller{kubeClientSet: kube, minioClientSet: miniofake.NewSimpleClientset(tenant.DeepCopy()), recorder: recorder}
	got, err := c.removePools(context.Background(), tenant, []string{"t1-pool-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Status.Pools) != 1 || got.Status.Pools[0].SSName != "t1-pool-0" {
		t.Errorf("status pools %v, want t1-pool-0 only", got.Status.Pools)
	}
	if _, err := kube.AppsV1().StatefulSets("ns").Get(context.Background(), "t1-pool-1", metav1.GetOptions{}); !k8serrors.IsNotFound(err) {
		t.Errorf("StatefulSet t1-pool-1: %v, want deleted", err)
	}
	if !hasEvent(drain(recorder), "PoolRemoved") {
		t.Error("no PoolRemoved event")
	}
	// again, with the StatefulSet gone already: nothing fails
	if _, err := c.removePools(context.Background(), got, []string{"t1-pool-1"}); err != nil {
		t.Errorf("second removal: %v", err)
	}
}
