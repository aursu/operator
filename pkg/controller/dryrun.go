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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"github.com/minio/operator/pkg/restarts"
	appsv1 "k8s.io/api/apps/v1"
)

// dryRunTTL bounds how long a dry-run result is reused for an unchanged
// StatefulSet: a webhook installed meanwhile changes what the API server
// would store without changing the StatefulSet.
const dryRunTTL = 10 * time.Minute

// dryRunCache remembers the result of the server-side dry-run update of each
// pool StatefulSet (restarts.DesiredStatefulSet). Every sync of every tenant
// made one per pool, through admission and every webhook; for a StatefulSet
// whose resourceVersion and candidate did not change the answer is the same
// (fork note 45). One entry per StatefulSet; entries past the ttl go with the
// next put (fork note 53).
type dryRunCache struct {
	mu      sync.Mutex
	entries map[string]dryRunEntry
}

type dryRunEntry struct {
	key     string
	desired *appsv1.StatefulSet
	at      time.Time
}

func newDryRunCache() *dryRunCache {
	return &dryRunCache{entries: map[string]dryRunEntry{}}
}

// dryRunKey identifies a candidate: the StatefulSet's resourceVersion and a
// hash of the candidate's spec.
func dryRunKey(candidate *appsv1.StatefulSet) (string, error) {
	raw, err := json.Marshal(candidate.Spec)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return candidate.ResourceVersion + "/" + hex.EncodeToString(sum[:]), nil
}

func (d *dryRunCache) get(name, key string, now time.Time) *appsv1.StatefulSet {
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.entries[name]
	if !ok || e.key != key || now.Sub(e.at) > dryRunTTL {
		return nil
	}
	return e.desired.DeepCopy()
}

func (d *dryRunCache) put(name, key string, desired *appsv1.StatefulSet, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for other, e := range d.entries {
		// An entry past the ttl is never used again; one of a StatefulSet
		// that is gone (a pool removed, a tenant deleted) would otherwise
		// stay for the life of the Operator (fork note 53).
		if now.Sub(e.at) > dryRunTTL {
			delete(d.entries, other)
		}
	}
	d.entries[name] = dryRunEntry{key: key, desired: desired.DeepCopy(), at: now}
}

// desiredStatefulSet is restarts.DesiredStatefulSet, reused while the
// StatefulSet and the candidate are unchanged.
func (c *Controller) desiredStatefulSet(ctx context.Context, candidate *appsv1.StatefulSet) (*appsv1.StatefulSet, error) {
	if c.dryRuns == nil {
		return restarts.DesiredStatefulSet(ctx, c.kubeClientSet, candidate)
	}
	name := candidate.Namespace + "/" + candidate.Name
	key, err := dryRunKey(candidate)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if desired := c.dryRuns.get(name, key, now); desired != nil {
		return desired, nil
	}
	desired, err := restarts.DesiredStatefulSet(ctx, c.kubeClientSet, candidate)
	if err != nil {
		return nil, err
	}
	c.dryRuns.put(name, key, desired, now)
	return desired, nil
}
