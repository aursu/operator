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
	"fmt"
	"sync"
	"testing"
	"time"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/restarts"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	k8stesting "k8s.io/client-go/testing"
)

// The pods of a restart of the class Servers are deleted concurrently (fork
// note 62).

// barrierClient passes every pod delete on only once n of them have arrived,
// or fails it after a timeout: deletes sent one after another never get
// through. The fake clientset itself cannot tell, it runs its reactors under
// one lock.
type barrierClient struct {
	kubernetes.Interface
	n       int
	mu      sync.Mutex
	arrived int
	all     chan struct{}
}

type barrierCoreV1 struct {
	typedcorev1.CoreV1Interface
	b *barrierClient
}

type barrierPods struct {
	typedcorev1.PodInterface
	b *barrierClient
}

func (c *barrierClient) CoreV1() typedcorev1.CoreV1Interface {
	return barrierCoreV1{CoreV1Interface: c.Interface.CoreV1(), b: c}
}

func (c barrierCoreV1) Pods(namespace string) typedcorev1.PodInterface {
	return barrierPods{PodInterface: c.CoreV1Interface.Pods(namespace), b: c.b}
}

func (p barrierPods) Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error {
	p.b.mu.Lock()
	p.b.arrived++
	if p.b.arrived == p.b.n {
		close(p.b.all)
	}
	p.b.mu.Unlock()
	select {
	case <-p.b.all:
		return p.PodInterface.Delete(ctx, name, opts)
	case <-time.After(5 * time.Second):
		return fmt.Errorf("delete of pod %s sent alone: the deletes are not concurrent", name)
	}
}

func restartStates(pods []*corev1.Pod) []restarts.PodState {
	states := make([]restarts.PodState, len(pods))
	for i, p := range pods {
		states[i] = restarts.PodState{Pod: p}
	}
	return states
}

func TestDeleteRestartPodsConcurrently(t *testing.T) {
	ss := benchLive(t, benchTemplate("minio:v1", "/tmp/a"), 4)
	var pods []*corev1.Pod
	var objs []runtime.Object
	for i, node := range []string{"node-a", "node-b", "node-c", "node-d"} {
		p := benchPod(ss, fmt.Sprintf("t1-pool-0-%d", i), node, "rev1", true)
		pods = append(pods, p)
		objs = append(objs, p)
	}
	b := newRestartBench(t, miniov2.HealthStatusGreen, objs...)
	b.c.kubeClientSet = &barrierClient{Interface: b.kube, n: len(pods), all: make(chan struct{})}
	if err := b.c.deleteRestartPods(context.Background(), "ns/t1", restartStates(pods)); err != nil {
		t.Fatal(err)
	}
	if got := b.deleted(); len(got) != len(pods) {
		t.Fatalf("deleted %v, want every pod", got)
	}
}

// A pod that cannot be deleted does not hold back the others; its deletion
// is not expected, the others' are.
func TestDeleteRestartPodsOneFails(t *testing.T) {
	ss := benchLive(t, benchTemplate("minio:v1", "/tmp/a"), 3)
	var pods []*corev1.Pod
	var objs []runtime.Object
	for i, node := range []string{"node-a", "node-b", "node-c"} {
		p := benchPod(ss, fmt.Sprintf("t1-pool-0-%d", i), node, "rev1", true)
		pods = append(pods, p)
		objs = append(objs, p)
	}
	b := newRestartBench(t, miniov2.HealthStatusGreen, objs...)
	refused := errors.New("the API server refused it")
	b.kube.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.(k8stesting.DeleteActionImpl).GetName() == "t1-pool-0-1" {
			return true, nil, refused
		}
		return false, nil, nil
	})
	err := b.c.deleteRestartPods(context.Background(), "ns/t1", restartStates(pods))
	if !errors.Is(err, refused) {
		t.Fatalf("error %v, want the refusal", err)
	}
	for _, p := range pods {
		_, getErr := b.kube.CoreV1().Pods("ns").Get(context.Background(), p.Name, metav1.GetOptions{})
		gone := getErr != nil
		if gone != (p.Name != "t1-pool-0-1") {
			t.Errorf("pod %s gone: %v", p.Name, gone)
		}
		if pending := b.c.restartExpectations.Pending("ns/t1", p.UID); pending != (p.Name != "t1-pool-0-1") {
			t.Errorf("pod %s: deletion expected %v", p.Name, pending)
		}
	}
}
