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
	corev1 "k8s.io/api/core/v1"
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
		{"7 x 2, EC:4, 2 drives already offline", poolLayout{Data: 10, Parity: 4, DrivesPerServerInSet: 2, Unavailable: 2}, 1},
		{"7 x 2, EC:4, 3 drives already offline", poolLayout{Data: 10, Parity: 4, DrivesPerServerInSet: 2, Unavailable: 3}, 0},
		{"4 x 8 in sets of 16, EC:4, 1 drive offline", poolLayout{Data: 12, Parity: 4, DrivesPerServerInSet: 4, Unavailable: 1}, 0},
		{"6 x 1, EC:3 (data = parity), 1 drive healing", poolLayout{Data: 3, Parity: 3, DrivesPerServerInSet: 1, Unavailable: 1}, 1},
		{"more unavailable than parity", poolLayout{Data: 10, Parity: 4, DrivesPerServerInSet: 2, Unavailable: 6}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := serversPoolCanLose(tt.layout); got != tt.want {
				t.Errorf("serversPoolCanLose(%+v) = %d, want %d", tt.layout, got, tt.want)
			}
		})
	}
}

// storageInfoFor answers as the server does: the drive ellipsis varies slowest,
// the host fastest (host1/data1, host2/data1, ...), every setSize consecutive
// drives form a set; one parity for all pools (pool 0's), StandardSCData = set
// size - that parity, DrivesPerSet per pool, no StandardSCParities.
func storageInfoFor(pools []struct{ servers, drives, setSize, parity int }) madmin.StorageInfo {
	var info madmin.StorageInfo
	info.Backend.StandardSCParity = pools[0].parity
	for p, pool := range pools {
		info.Backend.StandardSCData = append(info.Backend.StandardSCData, pool.setSize-pools[0].parity)
		info.Backend.DrivesPerSet = append(info.Backend.DrivesPerSet, pool.setSize)
		n := 0
		for d := 0; d < pool.drives; d++ {
			for s := 0; s < pool.servers; s++ {
				info.Disks = append(info.Disks, madmin.Disk{
					Endpoint:  fmt.Sprintf("https://t-pool-%d-%d.t-hl.ns.svc.cluster.local:9000/export%d", p, s, d),
					PoolIndex: p,
					SetIndex:  n / pool.setSize,
					State:     madmin.DriveStateOk,
				})
				n++
			}
		}
	}
	return info
}

func TestPoolLayouts(t *testing.T) {
	info := storageInfoFor([]struct{ servers, drives, setSize, parity int }{
		{7, 2, 14, 4}, // one set of 14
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
	servers := []int{7, 4, 16}
	for i := range want {
		if got[i].Data != want[i].Data || got[i].Parity != want[i].Parity ||
			got[i].DrivesPerServerInSet != want[i].DrivesPerServerInSet || got[i].Unavailable != 0 {
			t.Errorf("pool %d: %+v, want %+v", i, got[i], want[i])
		}
		if len(got[i].Servers) != servers[i] {
			t.Errorf("pool %d: %d servers, want %d", i, len(got[i].Servers), servers[i])
		}
	}

	// one parity for all pools (pool 0's); the data drives per pool from its set
	mixed := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{4, 4, 16, 4}, {4, 2, 8, 4}})
	got, err = poolLayouts(mixed)
	if err != nil {
		t.Fatal(err)
	}
	if got[1].Data != 4 || got[1].Parity != 4 {
		t.Errorf("4 x 2 in sets of 8 after a pool with sets of 16: data %d parity %d, want 4 and 4", got[1].Data, got[1].Parity)
	}
	if n := serversPoolCanLose(got[1]); n != 1 {
		t.Errorf("4 x 2, EC:4 (data = parity): can lose %d servers, want 1", n)
	}

	// drives offline or healing: the most of one set
	degraded := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{7, 2, 14, 4}})
	degraded.Disks[0].State = madmin.DriveStateOffline // t-pool-0-0
	degraded.Disks[1].Healing = true                   // t-pool-0-1
	degraded.Disks[2].State = madmin.DriveStateOffline // t-pool-0-2
	got, err = poolLayouts(degraded)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Unavailable != 3 {
		t.Errorf("unavailable %d, want 3", got[0].Unavailable)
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
	empty.Backend.DrivesPerSet = append(empty.Backend.DrivesPerSet, 4)
	if _, err := poolLayouts(empty); err == nil {
		t.Error("pool without drives: want an error")
	}
}

func TestPoolParity(t *testing.T) {
	for _, tt := range []struct{ set, reported, data, parity int }{
		{16, 4, 12, 4},
		{14, 4, 10, 4},
		{6, 4, 3, 3}, // a report the server would not start with: capped
		{4, 4, 2, 2},
		{2, 1, 1, 1},
	} {
		if d, p := poolParity(tt.set, tt.reported); d != tt.data || p != tt.parity {
			t.Errorf("poolParity(%d, %d) = %d, %d; want %d, %d", tt.set, tt.reported, d, p, tt.data, tt.parity)
		}
	}
}

func TestEndpointServer(t *testing.T) {
	for in, want := range map[string]string{
		"https://t-pool-0-3.t-hl.ns.svc.cluster.local:9000/export0": "t-pool-0-3",
		"http://t-pool-0-3.t-hl.ns.svc.cluster.local/export0":       "t-pool-0-3",
		"http://10.0.0.5:9000/export0":                              "10.0.0.5",
		"/export0":                                                  "",
	} {
		if got := endpointServer(in); got != want {
			t.Errorf("endpointServer(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLayoutMismatch(t *testing.T) {
	info := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{7, 2, 14, 4}, {7, 2, 14, 4}})
	layouts, err := poolLayouts(info)
	if err != nil {
		t.Fatal(err)
	}
	if msg := layoutMismatch(pdbTestTenant(nil, 7, 7), layouts, true); msg != "" {
		t.Errorf("matching layout: %s", msg)
	}
	if msg := layoutMismatch(pdbTestTenant(nil, 7), layouts, true); msg == "" {
		t.Error("one pool in the spec, two reported: want a mismatch")
	}
	if msg := layoutMismatch(pdbTestTenant(nil, 7, 8), layouts, true); msg == "" {
		t.Error("8 servers in the spec, 7 reported: want a mismatch")
	}
	// pool-1 replaced by pool-2 in the spec while the servers run the old arguments
	swapped := pdbTestTenant(nil, 7, 7)
	swapped.Spec.Pools[1].Name = "pool-2"
	if msg := layoutMismatch(swapped, layouts, true); msg == "" {
		t.Error("the second pool's servers are pool-1's, the spec names pool-2: want a mismatch")
	}
	// pool-1 replaced by pool-1-b: its servers t-pool-1-<n> are not pods of t-pool-1-b
	longer := pdbTestTenant(nil, 7, 7)
	longer.Spec.Pools[0].Name = "pool"
	if msg := layoutMismatch(longer, layouts, true); msg == "" {
		t.Error("servers t-pool-0-<n> taken for pods of t-pool: want a mismatch")
	}
	// a hosts template: server names are not pod names, only the counts are checked
	if msg := layoutMismatch(swapped, layouts, false); msg != "" {
		t.Errorf("hosts template: %s", msg)
	}
}

func TestIsPodOf(t *testing.T) {
	for _, tt := range []struct {
		name, ss string
		want     bool
	}{
		{"t-pool-0-3", "t-pool-0", true},
		{"t-pool-0-12", "t-pool-0", true},
		{"t-pool-0-b-3", "t-pool-0", false},
		{"t-pool-0-", "t-pool-0", false},
		{"t-pool-03", "t-pool-0", false},
		{"t-pool-0-3", "t-pool", false},
	} {
		if got := isPodOf(tt.name, tt.ss); got != tt.want {
			t.Errorf("isPodOf(%q, %q) = %v, want %v", tt.name, tt.ss, got, tt.want)
		}
	}
}

func TestWantedPDBMaxUnavailable(t *testing.T) {
	tests := []struct {
		annotations map[string]string
		want        int
	}{
		{nil, 1},
		{map[string]string{PDBMaxUnavailableAnnotation: "2"}, 2},
		{map[string]string{PDBMaxUnavailableAnnotation: "0"}, 1},
		{map[string]string{PDBMaxUnavailableAnnotation: "two"}, 1},
	}
	for _, tt := range tests {
		tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t", Annotations: tt.annotations}}
		if got := wantedPDBMaxUnavailable(tenant); got != tt.want {
			t.Errorf("%v: got %d, want %d", tt.annotations, got, tt.want)
		}
	}
}

func TestPDBModeOf(t *testing.T) {
	tests := []struct {
		env        string
		annotation string
		want       pdbMode
	}{
		{"", "", pdbOff},
		{"off", "", pdbOff},
		{"on", "", pdbOn},
		{" ON ", "", pdbOn},
		{"true", "", pdbOn},
		{"1", "", pdbOn},
		{"no", "", pdbOff},
		{"", "enabled", pdbOn},
		{"", " Enabled ", pdbOn},
		{"on", "disabled", pdbDelete},
		{"", "disabled", pdbDelete},
		{"on", "maybe", pdbOn},
		{"", "maybe", pdbOff},
	}
	for _, tt := range tests {
		t.Setenv(PDBEnv, tt.env)
		tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t", Namespace: "ns"}}
		if tt.annotation != "" {
			tenant.Annotations = map[string]string{PDBAnnotation: tt.annotation}
		}
		if got := pdbModeOf(tenant); got != tt.want {
			t.Errorf("%s=%q, annotation %q: mode %d, want %d", PDBEnv, tt.env, tt.annotation, got, tt.want)
		}
	}
}

// Off by default: no budget created, changed or deleted - the ones the upstream
// Operator v6 left included; the annotation turns them on for one tenant.
func TestPoolDisruptionBudgetsOffByDefault(t *testing.T) {
	ctx := context.Background()
	t.Setenv(PDBEnv, "")
	twoPools := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{7, 2, 14, 4}, {7, 2, 14, 4}})

	tenant := pdbTestTenant(nil, 7, 7)
	c, cli := pdbTestController(t, v6PDB(tenant, "pool-0", true))
	if err := c.syncPoolDisruptionBudgets(ctx, tenant, twoPools, nil); err != nil {
		t.Fatal(err)
	}
	if pdb := getPDB(t, cli, "t-pool-0"); pdb == nil || pdb.Spec.MinAvailable == nil || pdb.Spec.MaxUnavailable != nil {
		t.Errorf("off: the v6 budget was changed or deleted: %+v", pdb)
	}
	if getPDB(t, cli, "t-pool-1") != nil {
		t.Error("off: a budget was created")
	}

	tenant = pdbTestTenant(map[string]string{PDBAnnotation: "enabled"}, 7, 7)
	c, cli = pdbTestController(t, v6PDB(tenant, "pool-0", true))
	if err := c.syncPoolDisruptionBudgets(ctx, tenant, twoPools, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"t-pool-0", "t-pool-1"} {
		if pdb := getPDB(t, cli, name); pdb == nil || pdb.Spec.MaxUnavailable == nil || pdb.Spec.MaxUnavailable.IntValue() != 1 {
			t.Errorf("enabled by annotation: %s = %+v, want maxUnavailable 1", name, pdb)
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
	t.Setenv(PDBEnv, "on")
	twoPools := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{7, 2, 14, 4}, {7, 2, 14, 4}})
	onePool := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{7, 2, 14, 4}})

	t.Run("takes over the v6 budget and creates the missing one", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7, 7)
		c, cli := pdbTestController(t, v6PDB(tenant, "pool-0", true))
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, twoPools, nil); err != nil {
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
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool, nil); err != nil {
			t.Fatal(err)
		}
		if got := getPDB(t, cli, "t-pool-0").Spec.MaxUnavailable.IntValue(); got != 2 {
			t.Errorf("maxUnavailable %d, want 2", got)
		}
	})

	t.Run("a budget the tenant does not own is left alone", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7)
		c, cli := pdbTestController(t, v6PDB(tenant, "pool-0", false))
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool, nil); err != nil {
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
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool, nil); err != nil {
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
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, twoPools, nil); err != nil {
			t.Fatal(err)
		}
		if getPDB(t, cli, "t-pool-0").Spec.MinAvailable == nil {
			t.Error("budget changed while the pools disagree")
		}
	})

	t.Run("disabled: the sync leaves them, the delete takes the tenant's, others stay", func(t *testing.T) {
		tenant := pdbTestTenant(map[string]string{PDBAnnotation: "disabled"}, 7, 7)
		other := v6PDB(tenant, "pool-1", false)
		c, cli := pdbTestController(t, v6PDB(tenant, "pool-0", true), other)
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, twoPools, nil); err != nil {
			t.Fatal(err)
		}
		if getPDB(t, cli, "t-pool-0").Spec.MinAvailable == nil {
			t.Error("disabled: the sync changed a budget")
		}
		if err := c.deletePoolDisruptionBudgets(ctx, tenant); err != nil {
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
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, info, nil); err != nil {
			t.Fatal(err)
		}
		if getPDB(t, cli, "t-pool-0") != nil {
			t.Error("budget kept for a pool that cannot lose a server")
		}
	})

	t.Run("unhealthy pods: Kubernetes' default, also over an AlwaysAllow left behind", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7)
		old := v6PDB(tenant, "pool-0", true)
		always := policyv1.AlwaysAllow
		old.Spec.UnhealthyPodEvictionPolicy = &always
		c, cli := pdbTestController(t, old)
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool, nil); err != nil {
			t.Fatal(err)
		}
		if p := getPDB(t, cli, "t-pool-0").Spec.UnhealthyPodEvictionPolicy; p != nil {
			t.Errorf("unhealthyPodEvictionPolicy %v, want none (IfHealthyBudget)", *p)
		}
	})

	t.Run("a second sync changes nothing", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7)
		c, cli := pdbTestController(t)
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool, nil); err != nil {
			t.Fatal(err)
		}
		rv := getPDB(t, cli, "t-pool-0").ResourceVersion
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool, nil); err != nil {
			t.Fatal(err)
		}
		if got := getPDB(t, cli, "t-pool-0").ResourceVersion; got != rv {
			t.Errorf("resourceVersion %s -> %s: the budget was written again", rv, got)
		}
	})

	t.Run("offline and healing drives shrink the budget, down to 0", func(t *testing.T) {
		tenant := pdbTestTenant(map[string]string{PDBMaxUnavailableAnnotation: "2"}, 7)
		c, cli := pdbTestController(t)
		info := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{7, 2, 14, 4}})
		info.Disks[0].State = madmin.DriveStateOffline // t-pool-0-0
		info.Disks[1].State = madmin.DriveStateOffline // t-pool-0-1
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, info, nil); err != nil {
			t.Fatal(err)
		}
		if got := getPDB(t, cli, "t-pool-0").Spec.MaxUnavailable.IntValue(); got != 1 {
			t.Errorf("2 of 4 parity drives offline: maxUnavailable %d, want 1", got)
		}
		info.Disks[2].Healing = true // t-pool-0-2
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, info, nil); err != nil {
			t.Fatal(err)
		}
		if got := getPDB(t, cli, "t-pool-0").Spec.MaxUnavailable.IntValue(); got != 0 {
			t.Errorf("3 of 4 parity drives unavailable: maxUnavailable %d, want 0 (no eviction)", got)
		}
		for i := range info.Disks {
			info.Disks[i].State, info.Disks[i].Healing = madmin.DriveStateOk, false
		}
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, info, nil); err != nil {
			t.Fatal(err)
		}
		if got := getPDB(t, cli, "t-pool-0").Spec.MaxUnavailable.IntValue(); got != 2 {
			t.Errorf("drives back: maxUnavailable %d, want 2", got)
		}
	})

	t.Run("a server whose drives are not back keeps the budget down, Ready or not", func(t *testing.T) {
		// 4 servers x 8 drives in sets of 16, EC:4: one server is the whole parity
		tenant := pdbTestTenant(nil, 4)
		c, cli := pdbTestController(t)
		info := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{4, 8, 16, 4}})
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, info, nil); err != nil {
			t.Fatal(err)
		}
		if got := getPDB(t, cli, "t-pool-0").Spec.MaxUnavailable.IntValue(); got != 1 {
			t.Fatalf("all drives fine: maxUnavailable %d, want 1", got)
		}
		// t-pool-0-0 evicted, then Ready again before its peers see its drives
		for i := range info.Disks {
			if endpointServer(info.Disks[i].Endpoint) == "t-pool-0-0" {
				info.Disks[i].State = madmin.DriveStateOffline
			}
		}
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, info, nil); err != nil {
			t.Fatal(err)
		}
		if got := getPDB(t, cli, "t-pool-0").Spec.MaxUnavailable.IntValue(); got != 0 {
			t.Errorf("a server's drives offline: maxUnavailable %d, want 0 until they are back", got)
		}
	})

	t.Run("another budget covering the pods: none of the tenant's", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7, 7)
		own := v6PDB(tenant, "pool-0", true)
		foreign := &policyv1.PodDisruptionBudget{
			ObjectMeta: metav1.ObjectMeta{Name: "site-minio", Namespace: "ns"},
			Spec: policyv1.PodDisruptionBudgetSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{miniov2.TenantLabel: "t"}},
			},
		}
		pods := append(pdbTestPods(tenant, "pool-0", 7), pdbTestPods(tenant, "pool-1", 7)...)
		c, cli := pdbTestController(t, own, foreign)
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, twoPools, pods); err != nil {
			t.Fatal(err)
		}
		if getPDB(t, cli, "t-pool-0") != nil || getPDB(t, cli, "t-pool-1") != nil {
			t.Error("the tenant keeps a budget over pods another budget covers: every eviction would fail")
		}
		if getPDB(t, cli, "site-minio") == nil {
			t.Error("the other budget was deleted")
		}
	})

	t.Run("another budget with an empty selector (every pod of the namespace)", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7)
		all := &policyv1.PodDisruptionBudget{
			ObjectMeta: metav1.ObjectMeta{Name: "everything", Namespace: "ns"},
			Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{}},
		}
		c, cli := pdbTestController(t, all)
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool, pdbTestPods(tenant, "pool-0", 7)); err != nil {
			t.Fatal(err)
		}
		if getPDB(t, cli, "t-pool-0") != nil {
			t.Error("the tenant keeps a budget next to one that selects every pod")
		}
	})

	t.Run("another budget without a selector selects nothing", func(t *testing.T) {
		tenant := pdbTestTenant(nil, 7)
		none := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: "nothing", Namespace: "ns"}}
		c, cli := pdbTestController(t, none)
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, onePool, pdbTestPods(tenant, "pool-0", 7)); err != nil {
			t.Fatal(err)
		}
		if getPDB(t, cli, "t-pool-0") == nil {
			t.Error("no budget of the tenant's although the other budget selects no pod")
		}
	})

	t.Run("pools of different sets, one parity reported", func(t *testing.T) {
		tenant := pdbTestTenant(map[string]string{PDBMaxUnavailableAnnotation: "4"}, 4, 4)
		c, cli := pdbTestController(t)
		info := storageInfoFor([]struct{ servers, drives, setSize, parity int }{{4, 4, 16, 4}, {4, 2, 8, 4}})
		if err := c.syncPoolDisruptionBudgets(ctx, tenant, info, nil); err != nil {
			t.Fatal(err)
		}
		if got := getPDB(t, cli, "t-pool-1").Spec.MaxUnavailable.IntValue(); got != 1 {
			t.Errorf("4 x 2 in sets of 8 (EC:4, data = parity): maxUnavailable %d, want 1", got)
		}
	})
}

// pdbTestPods are the Ready pods of a pool.
func pdbTestPods(tenant *miniov2.Tenant, pool string, n int) []corev1.Pod {
	var pods []corev1.Pod
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("%s-%s-%d", tenant.Name, pool, i)
		pods = append(pods, corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: tenant.Namespace,
				Labels: map[string]string{miniov2.TenantLabel: tenant.Name, miniov2.PoolLabel: pool},
			},
			Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		})
	}
	return pods
}
