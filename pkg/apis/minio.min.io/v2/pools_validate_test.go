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

package v2

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// A tenant without pools is refused whether "pools" is missing or an empty
// list; the sync indexes the first pool (fork note 77).
func TestTenant_ValidateNoPools(t *testing.T) {
	for name, pools := range map[string][]Pool{"missing": nil, "empty list": {}} {
		t.Run(name, func(t *testing.T) {
			tenant := &Tenant{Spec: TenantSpec{
				Pools:         pools,
				Configuration: &corev1.LocalObjectReference{Name: "t1-env-configuration"},
			}}
			tenant.Name, tenant.Namespace = "t1", "ns"
			tenant.EnsureDefaults()
			if err := tenant.Validate(); err == nil {
				t.Fatal("Validate accepted a tenant without pools")
			}
		})
	}
}

// The host names of a tenant without pools are asked for outside the sync
// too; asking must not panic (fork note 77).
func TestTenant_AllMinIOHostsNoPools(t *testing.T) {
	tenant := &Tenant{Spec: TenantSpec{Pools: []Pool{}}}
	tenant.Name, tenant.Namespace = "t1", "ns"
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("AllMinIOHosts panicked: %v", r)
		}
	}()
	_ = tenant.AllMinIOHosts()
}
