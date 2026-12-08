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
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
)

// DefaultExpectationsTTL is how long a deletion is waited for before it is
// forgotten: an informer that never delivers the event must not stop a
// tenant for good.
const DefaultExpectationsTTL = 5 * time.Minute

// Expectations remember the pods the Operator deleted, by UID, until the pod
// informer has seen them go. Until then the informer cache still lists the
// pod, and a sync must not count it as running or delete it again (the
// expectations of Elastic's ECK operator). Keys are tenants,
// "namespace/name".
type Expectations struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	pending map[string]map[types.UID]time.Time
}

// NewExpectations returns empty expectations that forget a deletion after
// ttl.
func NewExpectations(ttl time.Duration) *Expectations {
	return &Expectations{
		ttl:     ttl,
		now:     time.Now,
		pending: map[string]map[types.UID]time.Time{},
	}
}

// ExpectDeletion records that the pod uid of tenant key is being deleted.
// Call it before the delete request: the informer may report the pod gone
// before the request returns (an unscheduled pod goes at once), and a
// deletion recorded after its observation would wait out the ttl. When the
// request fails, call ForgetDeletion.
func (e *Expectations) ExpectDeletion(key string, uid types.UID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pending[key] == nil {
		e.pending[key] = map[types.UID]time.Time{}
	}
	e.pending[key][uid] = e.now()
}

// DeletionObserved records that the informer has seen the pod uid of
// tenant key go. It is called from the pod informer's delete handler.
func (e *Expectations) DeletionObserved(key string, uid types.UID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.pending[key], uid)
	if len(e.pending[key]) == 0 {
		delete(e.pending, key)
	}
}

// ForgetDeletion drops a deletion of pod uid of tenant key that was expected
// but not made: the delete request failed.
func (e *Expectations) ForgetDeletion(key string, uid types.UID) {
	e.DeletionObserved(key, uid)
}

// Pending returns whether a deletion of pod uid of tenant key is still
// expected.
func (e *Expectations) Pending(key string, uid types.UID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.expire(key)
	_, ok := e.pending[key][uid]
	return ok
}

// Satisfied returns whether every deletion expected for tenant key has
// been observed or has expired.
func (e *Expectations) Satisfied(key string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.expire(key)
	return len(e.pending[key]) == 0
}

// expire drops the deletions of key older than the ttl. e.mu must be held.
func (e *Expectations) expire(key string) {
	now := e.now()
	for uid, at := range e.pending[key] {
		if now.Sub(at) > e.ttl {
			delete(e.pending[key], uid)
		}
	}
	if len(e.pending[key]) == 0 {
		delete(e.pending, key)
	}
}
