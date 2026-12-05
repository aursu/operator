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
	"errors"
	"testing"

	"github.com/minio/madmin-go/v3"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/client/clientset/versioned/fake"
)

// drives of a tenant as StorageInfo reports them
type drives struct {
	online, offline, healing int32
}

// TestTenantHealthStatus runs the status decision of updateHealthStatusForTenant: the
// cluster health check, then pods not running, then the drive counts. Before the fix
// the drive counts could raise the status: "no drive offline" made a tenant green whose
// servers answered 503, and a failed check kept the previous status.
func TestTenantHealthStatus(t *testing.T) {
	checkFailed := errors.New("context deadline exceeded")
	tests := []struct {
		name        string
		previous    miniov2.HealthStatus // the status the tenant carries before the check
		prevMessage string
		prevHealing int32 // drivesHealing the tenant carries before the check
		result      madmin.HealthResult
		checkErr    error
		podsRunning bool
		drives      *drives // nil: StorageInfo failed, the drive step does not run
		wantStatus  miniov2.HealthStatus
		wantMessage string
		wantHealing int32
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
			wantHealing: 1,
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
			name:        "healthy, StorageInfo failed, no status before",
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			wantStatus:  miniov2.HealthStatusGreen,
		},
		{
			name:        "previously yellow, healthy, StorageInfo failed: not raised",
			previous:    miniov2.HealthStatusYellow,
			prevMessage: HealthReduceAvailabilityMessage,
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			wantStatus:  miniov2.HealthStatusYellow,
			wantMessage: HealthReduceAvailabilityMessage,
		},
		{
			name:        "previously red, healthy, StorageInfo failed: not raised",
			previous:    miniov2.HealthStatusRed,
			prevMessage: HealthCheckFailedMessage,
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			wantStatus:  miniov2.HealthStatusRed,
			wantMessage: HealthCheckFailedMessage,
		},
		{
			name:        "previously red, healthy, all drives online: green again",
			previous:    miniov2.HealthStatusRed,
			prevMessage: HealthUnavailableMessage,
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			drives:      &drives{online: 8},
			wantStatus:  miniov2.HealthStatusGreen,
		},
		{
			name:        "previously yellow, check failed: red",
			previous:    miniov2.HealthStatusYellow,
			prevMessage: HealthReduceAvailabilityMessage,
			checkErr:    checkFailed,
			podsRunning: true,
			wantStatus:  miniov2.HealthStatusRed,
			wantMessage: HealthCheckFailedMessage,
		},
		{
			name:        "healthy, drives healing (StorageInfo flag)",
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			drives:      &drives{online: 8, healing: 2},
			wantStatus:  miniov2.HealthStatusYellow,
			wantMessage: HealthHealingMessage,
			wantHealing: 2,
		},
		{
			name:        "healthy, drives offline and healing: healing named",
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			drives:      &drives{online: 6, offline: 2, healing: 1},
			wantStatus:  miniov2.HealthStatusYellow,
			wantMessage: HealthHealingMessage,
			wantHealing: 1,
		},
		{
			name:        "previously healing, StorageInfo failed: count kept",
			previous:    miniov2.HealthStatusYellow,
			prevMessage: HealthHealingMessage,
			prevHealing: 2,
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			wantStatus:  miniov2.HealthStatusYellow,
			wantMessage: HealthHealingMessage,
			wantHealing: 2,
		},
		{
			name:        "previously healing, drives healed: count back to 0, green",
			previous:    miniov2.HealthStatusYellow,
			prevMessage: HealthHealingMessage,
			prevHealing: 2,
			result:      madmin.HealthResult{Healthy: true, WriteQuorum: 5},
			podsRunning: true,
			drives:      &drives{online: 8},
			wantStatus:  miniov2.HealthStatusGreen,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tenant := &miniov2.Tenant{}
			tenant.Status.HealthStatus = tt.previous
			tenant.Status.HealthMessage = tt.prevMessage
			tenant.Status.DrivesHealing = tt.prevHealing
			storedStatus, storedMessage := tt.previous, tt.prevMessage

			applyClusterHealth(tenant, tt.result, tt.checkErr)
			if tt.checkErr == nil {
				if !tt.podsRunning {
					degradeHealth(tenant, miniov2.HealthStatusYellow, "")
				}
				if tt.drives != nil {
					tenant.Status.DrivesOnline = tt.drives.online
					tenant.Status.DrivesOffline = tt.drives.offline
					tenant.Status.DrivesHealing = max(int32(tt.result.HealingDrives), tt.drives.healing)
					applyDriveHealth(tenant)
				} else {
					// StorageInfo failed: not above the stored status
					degradeHealth(tenant, storedStatus, storedMessage)
				}
			}

			if tenant.Status.HealthStatus != tt.wantStatus || tenant.Status.HealthMessage != tt.wantMessage {
				t.Errorf("got %q %q, want %q %q", tenant.Status.HealthStatus, tenant.Status.HealthMessage, tt.wantStatus, tt.wantMessage)
			}
			if tenant.Status.DrivesHealing != tt.wantHealing {
				t.Errorf("drivesHealing %d, want %d", tenant.Status.DrivesHealing, tt.wantHealing)
			}
		})
	}
}

// TestCountDrives: a healing drive reports state "ok" and its healing flag; it counts as
// online and as healing.
func TestCountDrives(t *testing.T) {
	disks := []madmin.Disk{
		{State: madmin.DriveStateOk},
		{State: madmin.DriveStateOk, Healing: true},
		{State: madmin.DriveStateOffline},
		{State: madmin.DriveStateCorrupt},
	}
	online, offline, healing := countDrives(disks)
	if online != 2 || offline != 2 || healing != 1 {
		t.Errorf("got online %d offline %d healing %d, want 2 2 1", online, offline, healing)
	}
}

// TestUpdateHealthStatusConflict: the main reconcile wrote the status while the health
// check ran. The health fields computed by the check are written onto the latest
// version; the latest version's other fields (currentState) are kept.
func TestUpdateHealthStatusConflict(t *testing.T) {
	stored := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns"}}
	stored.Status.CurrentState = "Initialized"
	stored.Status.HealthStatus = miniov2.HealthStatusGreen
	cs := fake.NewSimpleClientset(stored)

	conflicts := 0
	cs.PrependReactor("update", "tenants", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() == "status" && conflicts == 0 {
			conflicts++
			return true, nil, k8serrors.NewConflict(schema.GroupResource{Group: "minio.min.io", Resource: "tenants"}, "t1", errors.New("the object has been modified"))
		}
		return false, nil, nil
	})

	checked := stored.DeepCopy()
	checked.Status.CurrentState = "stale state"
	checked.Status.HealthStatus = miniov2.HealthStatusRed
	checked.Status.HealthMessage = HealthCheckFailedMessage
	checked.Status.DrivesOffline = 4

	c := &Controller{minioClientSet: cs}
	if _, err := c.updateHealthStatus(context.Background(), checked); err != nil {
		t.Fatalf("updateHealthStatus: %v", err)
	}
	got, err := cs.MinioV2().Tenants("ns").Get(context.Background(), "t1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if conflicts != 1 {
		t.Errorf("conflicts: %d, want 1", conflicts)
	}
	if got.Status.HealthStatus != miniov2.HealthStatusRed || got.Status.HealthMessage != HealthCheckFailedMessage || got.Status.DrivesOffline != 4 {
		t.Errorf("health not written: %q %q offline %d", got.Status.HealthStatus, got.Status.HealthMessage, got.Status.DrivesOffline)
	}
	if got.Status.CurrentState != "Initialized" {
		t.Errorf("currentState %q, want the latest version's %q", got.Status.CurrentState, "Initialized")
	}
}

// TestHealthWriter: a write that would not change the status last read or written is
// not sent; a changed status is.
func TestHealthWriter(t *testing.T) {
	stored := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns"}}
	stored.Status.HealthStatus = miniov2.HealthStatusRed
	stored.Status.HealthMessage = HealthUnavailableMessage
	cs := fake.NewSimpleClientset(stored)
	writes := 0
	cs.PrependReactor("update", "tenants", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() == "status" {
			writes++
		}
		return false, nil, nil
	})

	c := &Controller{minioClientSet: cs}
	tenant := stored.DeepCopy()
	w := newHealthWriter(c, tenant)

	// the check found what is stored: nothing to write
	if _, err := w.write(context.Background(), tenant.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	if writes != 0 {
		t.Errorf("unchanged status: %d writes, want 0", writes)
	}

	// green now: written once, then not again
	tenant.Status.HealthStatus = miniov2.HealthStatusGreen
	tenant.Status.HealthMessage = ""
	for range 2 {
		if _, err := w.write(context.Background(), tenant.DeepCopy()); err != nil {
			t.Fatal(err)
		}
	}
	if writes != 1 {
		t.Errorf("changed status written %d times, want 1", writes)
	}
	got, err := cs.MinioV2().Tenants("ns").Get(context.Background(), "t1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status.HealthStatus != miniov2.HealthStatusGreen {
		t.Errorf("stored status %q, want green", got.Status.HealthStatus)
	}
}
