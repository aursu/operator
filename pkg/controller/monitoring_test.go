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
	"errors"
	"testing"

	"github.com/minio/madmin-go/v3"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
)

// drives of a tenant as StorageInfo reports them
type drives struct {
	online, offline int32
}

// TestTenantHealthStatus runs the status decision of updateHealthStatusForTenant: the
// cluster health check, then pods not running, then the drive counts. Before the fix
// the drive counts could raise the status: "no drive offline" made a tenant green whose
// servers answered 503, and a failed check kept the previous status.
func TestTenantHealthStatus(t *testing.T) {
	checkFailed := errors.New("context deadline exceeded")
	tests := []struct {
		name        string
		previous    miniov2.HealthStatus
		result      madmin.HealthResult
		checkErr    error
		podsRunning bool
		drives      *drives // nil: StorageInfo failed, the drive step does not run
		wantStatus  miniov2.HealthStatus
		wantMessage string
	}{
		{
			name:        "healthy, all drives online",
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			drives:      &drives{online: 8},
			wantStatus:  miniov2.HealthStatusGreen,
		},
		{
			name:        "503 from the cluster check, all drives online: stays red",
			result:      madmin.HealthResult{Healthy: false, WriteQuorum: 5},
			podsRunning: true,
			drives:      &drives{online: 8},
			wantStatus:  miniov2.HealthStatusRed,
			wantMessage: HealthUnavailableMessage,
		},
		{
			name:        "503 from the cluster check, drives offline: stays red",
			result:      madmin.HealthResult{Healthy: false, WriteQuorum: 5},
			podsRunning: true,
			drives:      &drives{online: 6, offline: 2},
			wantStatus:  miniov2.HealthStatusRed,
			wantMessage: HealthUnavailableMessage,
		},
		{
			name:        "check failed, previously green: red",
			previous:    miniov2.HealthStatusGreen,
			checkErr:    checkFailed,
			podsRunning: true,
			wantStatus:  miniov2.HealthStatusRed,
			wantMessage: HealthCheckFailedMessage,
		},
		{
			name:        "healthy, a pod not running, all drives online: stays yellow",
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: false,
			drives:      &drives{online: 8},
			wantStatus:  miniov2.HealthStatusYellow,
		},
		{
			name:        "healthy, a pod not running, drives offline: yellow with the reason",
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: false,
			drives:      &drives{online: 6, offline: 2},
			wantStatus:  miniov2.HealthStatusYellow,
			wantMessage: HealthReduceAvailabilityMessage,
		},
		{
			name:        "healthy, drives offline",
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			drives:      &drives{online: 6, offline: 2},
			wantStatus:  miniov2.HealthStatusYellow,
			wantMessage: HealthReduceAvailabilityMessage,
		},
		{
			name:        "healthy, drives healing",
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5, HealingDrives: 1},
			podsRunning: true,
			drives:      &drives{online: 8},
			wantStatus:  miniov2.HealthStatusYellow,
			wantMessage: HealthHealingMessage,
		},
		{
			name:        "healthy, fewer drives online than the write quorum",
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			drives:      &drives{online: 4, offline: 4},
			wantStatus:  miniov2.HealthStatusRed,
			wantMessage: HealthUnavailableMessage,
		},
		{
			name:        "healthy, StorageInfo failed",
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			wantStatus:  miniov2.HealthStatusGreen,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tenant := &miniov2.Tenant{}
			tenant.Status.HealthStatus = tt.previous

			applyClusterHealth(tenant, tt.result, tt.checkErr)
			if tt.checkErr == nil {
				if !tt.podsRunning {
					degradeHealth(tenant, miniov2.HealthStatusYellow, "")
				}
				if tt.drives != nil {
					tenant.Status.DrivesOnline = tt.drives.online
					tenant.Status.DrivesOffline = tt.drives.offline
					applyDriveHealth(tenant)
				}
			}

			if tenant.Status.HealthStatus != tt.wantStatus || tenant.Status.HealthMessage != tt.wantMessage {
				t.Errorf("got %q %q, want %q %q", tenant.Status.HealthStatus, tenant.Status.HealthMessage, tt.wantStatus, tt.wantMessage)
			}
		})
	}
}
