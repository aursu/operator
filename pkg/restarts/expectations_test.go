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
	"testing"
	"time"
)

func TestExpectations(t *testing.T) {
	clock := now
	e := NewExpectations(time.Minute)
	e.now = func() time.Time { return clock }

	if !e.Satisfied("ns/t1") {
		t.Fatal("empty expectations not satisfied")
	}
	e.ExpectDeletion("ns/t1", "uid-a")
	e.ExpectDeletion("ns/t1", "uid-b")
	e.ExpectDeletion("ns/t2", "uid-c")
	if e.Satisfied("ns/t1") || !e.Pending("ns/t1", "uid-a") {
		t.Fatal("expected deletions not pending")
	}
	if e.Pending("ns/t2", "uid-a") {
		t.Fatal("a deletion is pending for another tenant")
	}

	e.DeletionObserved("ns/t1", "uid-a")
	if e.Pending("ns/t1", "uid-a") || e.Satisfied("ns/t1") {
		t.Fatal("observed deletion still pending, or the other one gone")
	}
	e.DeletionObserved("ns/t1", "uid-b")
	if !e.Satisfied("ns/t1") {
		t.Fatal("all deletions observed but not satisfied")
	}
	e.ExpectDeletion("ns/t1", "uid-d")
	e.ForgetDeletion("ns/t1", "uid-d")
	if !e.Satisfied("ns/t1") {
		t.Fatal("forgotten deletion still pending")
	}
	// Observing an unknown pod is harmless.
	e.DeletionObserved("ns/t1", "uid-z")

	clock = clock.Add(2 * time.Minute)
	if !e.Satisfied("ns/t2") {
		t.Fatal("deletion past the ttl still pending")
	}
}
