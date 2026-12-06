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
	"fmt"
	"testing"

	"github.com/minio/madmin-go/v3"
	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	policyv1 "k8s.io/api/policy/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestServersPoolCanLose(t *testing.T) {
	tests := []struct {
		name   string
		layout poolLayout
		want   int
	}{
		{"7 servers x 1 drive, set of 7, EC:3", poolLayout{Data: 4, Parity: 3, DrivesPerServerInSet: 1}, 3},
		{"6 servers x 1 drive, set of 6, EC:3 (data = parity)", poolLayout{Data: 3, Parity: 3, DrivesPerServerInSet: 1}, 2},
		{"5 servers x 2 drives, set of 10, EC:4", poolLayout{Data: 6, Parity: 4, DrivesPerServerInSet: 2}, 2},
		{"7 servers x 2 drives, set of 14, EC:4", poolLayout{Data: 10, Parity: 4, DrivesPerServerInSet: 2}, 2},
		{"4 servers x 1 drive, set of 4, EC:2 (data = parity)", poolLayout{Data: 2, Parity: 2, DrivesPerServerInSet: 1}, 1},
		{"4 servers x 8 drives, sets of 16, EC:4", poolLayout{Data: 12, Parity: 4, DrivesPerServerInSet: 4}, 1},
		{"16 servers x 4 drives, sets of 16, EC:4", poolLayout{Data: 12, Parity: 4, DrivesPerServerInSet: 1}, 4},
		{"2 servers x 1 drive, EC:1", poolLayout{Data: 1, Parity: 1, DrivesPerServerInSet: 1}, 0},
		{"1 server x 4 drives, EC:2", poolLayout{Data: 2, Parity: 2, DrivesPerServerInSet: 4}, 0},
		{"4 servers x 4 drives, set of 16, EC:2", poolLayout{Data: 14, Parity: 2, DrivesPerServerInSet: 4}, 0},
		{"no parity", poolLayout{Data: 4, Parity: 0, DrivesPerServerInSet: 1}, 0},
		{"no drives counted", poolLayout{Data: 4, Parity: 2}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := serversPoolCanLose(tt.layout); got != tt.want {
				t.Errorf("serversPoolCanLose(%+v) = %d, want %d", tt.layout, got, tt.want)
			}
		})
	}
}

// storageInfoFor lays out the drives as the server does: the drive ellipsis
// varies slowest, the host fastest (host1/data1, host2/data1, ...), and every
// setSize consecutive drives form a set.
func storageInfoFor(pools []struct{ servers, drives, setSize, parity int }) madmin.StorageInfo {
	var info madmin.StorageInfo
	for p, pool := range pools {
		info.Backend.StandardSCData = append(info.Backend.StandardSCData, pool.setSize-pool.parity)
		info.Backend.StandardSCParities = append(info.Backend.StandardSCParities, pool.parity)
		n := 0
		for d := 0; d < pool.drives; d++ {
			for s := 0; s < pool.servers; s++ {
				info.Disks = append(info.Disks, madmin.Disk{
					Endpoint:  fmt.Sprintf("https://t-pool-%d-%d.t-hl.ns.svc.cluster.local:9000/export%d", p, s, d),
					PoolIndex: p,
					SetIndex:  n / pool.setSize,
				})
				n++
			}
		}
	}
	return info
}

func TestPoolLayouts(t *testing.T) {
	info := storageInfoFor([]struct{ servers, drives, setSize, parity int }{
		{7, 2, 14, 4}, // cryengine-prod
		{4, 8, 16, 4}, // two sets, each with 4 drives of every server
		{16, 1, 16, 4},
	})
	got, err := poolLayouts(info)
	if err != nil {
		t.Fatal(err)
	}
	want := []poolLayout{
		{Data: 10, Parity: 4, DrivesPerServerInSet: 2},
		{Data: 12, Parity: 4, DrivesPerServerInSet: 4},
		{Data: 12, Parity: 4, DrivesPerServerInSet: 1},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("poolLayouts = %+v, want %+v", got, want)
	}

	// a server that reports one parity for all pools
	info.Backend.StandardSCParities = nil
	info.Backend.StandardSCParity = 3
	got, err = poolLayouts(info)
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range got {
		if l.Parity != 3 {
			t.Errorf("pool %d parity %d, want 3", i, l.Parity)
		}
	}

	if _, err := poolLayouts(madmin.StorageInfo{}); err == nil {
		t.Error("no layout: want an error")
	}
	bad := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{4, 1, 4, 2}})
	bad.Disks[0].PoolIndex = 3
	if _, err := poolLayouts(bad); err == nil {
		t.Error("drive in an unknown pool: want an error")
	}
	empty := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{4, 1, 4, 2}})
	empty.Backend.StandardSCData = append(empty.Backend.StandardSCData, 2)
	empty.Backend.StandardSCParities = append(empty.Backend.StandardSCParities, 2)
	if _, err := poolLayouts(empty); err == nil {
		t.Error("pool without drives: want an error")
	}
}

func TestWantedPDBMaxUnavailable(t *testing.T) {
	tests := []struct {
		annotations map[string]string
		want        int
		enabled     bool
	}{
		{nil, 1, true},
		{map[string]string{PDBAnnotation: "disabled"}, 0, false},
		{map[string]string{PDBAnnotation: " Disabled "}, 0, false},
		{map[string]string{PDBMaxUnavailableAnnotation: "2"}, 2, true},
		{map[string]string{PDBMaxUnavailableAnnotation: "0"}, 1, true},
		{map[string]string{PDBMaxUnavailableAnnotation: "two"}, 1, true},
	}
	for _, tt := range tests {
		tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t", Annotations: tt.annotations}}
		got, enabled := wantedPDBMaxUnavailable(tenant)
		if got != tt.want || enabled != tt.enabled {
			t.Errorf("%v: got (%d, %v), want (%d, %v)", tt.annotations, got, enabled, tt.want, tt.enabled)
		}
	}
}

func pdbTestTenant(annotations map[string]string, pools ...int32) *miniov2.Tenant {
	tenant := &miniov2.Tenant{
		TypeMeta:   metav1.TypeMeta{APIVersion: "minio.min.io/v2", Kind: "Tenant"},
		ObjectMeta: metav1.ObjectMeta{Name: "t", Namespace: "ns", UID: types.UID("tenant-uid"), Annotations: annotations},
	}
	for i, servers := range pools {
		tenant.Spec.Pools = append(tenant.Spec.Pools, miniov2.Pool{Name: fmt.Sprintf("pool-%d", i), Servers: servers})
	}
	return tenant
}

// v6PDB is a budget as the upstream Operator v6 left it.
func v6PDB(tenant *miniov2.Tenant, pool string, owned bool) *policyv1.PodDisruptionBudget {
	minAvailable := intstr.FromInt32(4)
	pdb := &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{
			Name:      tenant.Name + "-" + pool,
			Namespace: tenant.Namespace,
			Labels:    map[string]string{miniov2.TenantLabel: tenant.Name, miniov2.PoolLabel: pool},
		},
		Spec: policyv1.PodDisruptionBudgetSpec{
			MinAvailable: &minAvailable,
			Selector:     &metav1.LabelSelector{MatchLabels: map[string]string{miniov2.TenantLabel: tenant.Name, miniov2.PoolLabel: pool}},
		},
	}
	if owned {
		yes := true
		pdb.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: "minio.min.io/v2", Kind: "Tenant", Name: tenant.Name, UID: tenant.UID,
			Controller: &yes, BlockOwnerDeletion: &yes,
		}}
	}
	return pdb
}

func pdbTestController(t *testing.T, objs ...client.Object) (*Controller, client.Client) {
	t.Helper()
	scheme := k8sruntime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := miniov2.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return &Controller{k8sClient: cli}, cli
}

func getPDB(t *testing.T, cli client.Client, name string) *policyv1.PodDisruptionBudget {
	t.Helper()
	pdb := &policyv1.PodDisruptionBudget{}
	err := cli.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: name}, pdb)
	if k8serrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return pdb
}

func TestSyncPoolDisruptionBudgets(t *testing.T) {
	ctx := context.Background()
	twoPools := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{7, 2, 14, 4}, {7, 2, 14, 4}})
	onePool := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{7, 2, 14, 4}})

	t.Run("takes over the v6 budget and creates the missing one", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7, 7)
		c, cli := pdbTestController(t, v6PDB(tenant, "pool-0", true))
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, twoPools); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"t-pool-0", "t-pool-1"} {
			pdb := getPDB(t, cli, name)
			if pdb == nil {
				t.Fatalf("%s missing", name)
			}
			if pdb.Spec.MinAvailable != nil {
				t.Errorf("%s: minAvailable %v left", name, pdb.Spec.MinAvailable)
			}
			if pdb.Spec.MaxUnavailable == nil || pdb.Spec.MaxUnavailable.IntValue() != 1 {
				t.Errorf("%s: maxUnavailable %v, want 1", name, pdb.Spec.MaxUnavailable)
			}
			if !metav1.IsControlledBy(pdb, tenant) {
				t.Errorf("%s: not controlled by the tenant", name)
			}
		}
	})

	t.Run("the annotation asks for more, the layout caps it", func(t *testing.T) {
		tenant := pdbTestTenant(map[string]string{PDBMaxUnavailableAnnotation: "5"}, 7)
		c, cli := pdbTestController(t)
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool); err != nil {
			t.Fatal(err)
		}
		if got := getPDB(t, cli, "t-pool-0").Spec.MaxUnavailable.IntValue(); got != 2 {
			t.Errorf("maxUnavailable %d, want 2", got)
		}
	})

	t.Run("a budget the tenant does not own is left alone", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7)
		c, cli := pdbTestController(t, v6PDB(tenant, "pool-0", false))
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool); err != nil {
			t.Fatal(err)
		}
		pdb := getPDB(t, cli, "t-pool-0")
		if pdb.Spec.MinAvailable == nil || pdb.Spec.MaxUnavailable != nil {
			t.Errorf("foreign budget changed: %+v", pdb.Spec)
		}
	})

	t.Run("the budget of a pool no longer in the spec is deleted", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7)
		c, cli := pdbTestController(t, v6PDB(tenant, "pool-0", true), v6PDB(tenant, "pool-1", true))
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool); err != nil {
			t.Fatal(err)
		}
		if getPDB(t, cli, "t-pool-1") != nil {
			t.Error("t-pool-1 not deleted")
		}
		if getPDB(t, cli, "t-pool-0") == nil {
			t.Error("t-pool-0 deleted")
		}
	})

	t.Run("spec and layout disagree: nothing changes", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7)
		c, cli := pdbTestController(t, v6PDB(tenant, "pool-0", true))
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, twoPools); err != nil {
			t.Fatal(err)
		}
		if getPDB(t, cli, "t-pool-0").Spec.MinAvailable == nil {
			t.Error("budget changed while the pools disagree")
		}
	})

	t.Run("disabled: the tenant's budgets go, others stay", func(t *testing.T) {
		tenant := pdbTestTenant(map[string]string{PDBAnnotation: "disabled"}, 7, 7)
		other := v6PDB(tenant, "pool-1", false)
		c, cli := pdbTestController(t, v6PDB(tenant, "pool-0", true), other)
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, twoPools); err != nil {
			t.Fatal(err)
		}
		if getPDB(t, cli, "t-pool-0") != nil {
			t.Error("owned budget not deleted")
		}
		if getPDB(t, cli, "t-pool-1") == nil {
			t.Error("foreign budget deleted")
		}
	})

	t.Run("one server cannot be spared: no budget", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 4)
		c, cli := pdbTestController(t, v6PDB(tenant, "pool-0", true))
		info := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{4, 4, 16, 2}})
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, info); err != nil {
			t.Fatal(err)
		}
		if getPDB(t, cli, "t-pool-0") != nil {
			t.Error("budget kept for a pool that cannot lose a server")
		}
	})
}
