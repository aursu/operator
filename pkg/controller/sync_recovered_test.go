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
	"testing"
	"time"

	queue "k8s.io/client-go/util/workqueue"
)

// A panic in the sync of one key goes back to the queue as an error, and the
// worker goes on with the next key (fork note 77).
func TestProcessNextItem_SyncPanic(t *testing.T) {
	q := queue.NewRateLimitingQueueWithConfig(
		queue.NewItemExponentialFailureRateLimiter(time.Millisecond, time.Millisecond),
		queue.RateLimitingQueueConfig{Name: "test"})
	defer q.ShutDown()

	var synced []string
	syncer := func(key string) (Result, error) {
		synced = append(synced, key)
		if key == "ns/broken" {
			panic("index out of range [0] with length 0")
		}
		return Result{}, nil
	}

	q.Add("ns/broken")
	q.Add("ns/healthy")
	for i := 0; i < 2; i++ {
		if !processNextItem(q, syncer) {
			t.Fatal("processNextItem stopped the worker")
		}
	}
	if len(synced) != 2 || synced[1] != "ns/healthy" {
		t.Fatalf("synced %v, want ns/broken then ns/healthy", synced)
	}
	if n := q.NumRequeues("ns/broken"); n != 1 {
		t.Fatalf("ns/broken requeued %d times, want 1", n)
	}
	if n := q.NumRequeues("ns/healthy"); n != 0 {
		t.Fatalf("ns/healthy requeued %d times, want 0", n)
	}
}
