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

package utils

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
)

func pod(name string, labels map[string]string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: labels}}
}

// TestNewPodInformer: the informer syncs, lists only pods with the tenant label, and
// passes a pod added later to its handlers. The fake clientset does not do streaming
// lists (WatchListClient), so the defect of note 13 itself is shown on a cluster, not
// here; this test guards the selector and the event path of the new informer.
func TestNewPodInformer(t *testing.T) {
	const tenantLabel = "v1.min.io/tenant"
	client := fake.NewSimpleClientset(
		pod("t1-pool-0-0", map[string]string{tenantLabel: "t1"}),
		pod("other", map[string]string{"app": "other"}),
	)
	informer := NewPodInformer(client, tenantLabel)

	added := make(chan string, 4)
	if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) { added <- obj.(*corev1.Pod).Name },
	}); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	defer close(stop)
	go informer.Run(stop)
	if !cache.WaitForCacheSync(stop, informer.HasSynced) {
		t.Fatal("pod informer did not sync")
	}

	keys := informer.GetStore().ListKeys()
	if len(keys) != 1 || keys[0] != "ns/t1-pool-0-0" {
		t.Errorf("store after sync: %v, want [ns/t1-pool-0-0]", keys)
	}
	if name := <-added; name != "t1-pool-0-0" {
		t.Errorf("first add event for %q", name)
	}

	if _, err := client.CoreV1().Pods("ns").Create(context.Background(), pod("t1-pool-0-1", map[string]string{tenantLabel: "t1"}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case name := <-added:
		if name != "t1-pool-0-1" {
			t.Errorf("add event for %q, want t1-pool-0-1", name)
		}
	case <-time.After(5 * time.Second):
		t.Error("no add event for a pod created after the sync")
	}
}
