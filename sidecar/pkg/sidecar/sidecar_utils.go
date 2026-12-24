// This file is part of MinIO Operator
// Copyright (c) 2023 MinIO, Inc.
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

package sidecar

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	clientset "github.com/minio/operator/pkg/client/clientset/versioned"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

func init() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)
}

// StartSideCar instantiates kube clients and starts the side-car controller
func StartSideCar(tenantName string) {
	log.Println("Starting Sidecar")
	cfg, err := rest.InClusterConfig()
	if err != nil {
		panic(err)
	}

	if err != nil {
		klog.Fatalf("Error building kubeconfig: %s", err.Error())
	}

	kubeClient, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		klog.Fatalf("Error building Kubernetes clientset: %s", err.Error())
	}

	controllerClient, err := clientset.NewForConfig(cfg)
	if err != nil {
		klog.Fatalf("Error building MinIO clientset: %s", err.Error())
	}

	namespace := v2.GetNSFromFile()
	// get the only tenant in this namespace
	tenant, err := controllerClient.MinioV2().Tenants(namespace).Get(context.Background(), tenantName, metav1.GetOptions{})
	if err != nil {
		log.Fatal(err)
	}

	tenant.EnsureDefaults()

	controller := NewSideCarController(kubeClient, controllerClient, namespace, tenantName)
	controller.ws = configureWebhookServer(controller)
	controller.probeServer = configureProbesServer(tenant)
	controller.sidecar = configureSidecarServer(controller)

	// SIGTERM is how the kubelet stops the container when the pod is
	// deleted: stop serving and exit 0, so the pod does not end Failed
	// (fork note 87).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serveUntilDone(ctx, controller.ws, controller.probeServer, controller.sidecar); err != nil {
		klog.Fatal(err)
	}
	log.Println("Sidecar stopped")
}

// sidecarShutdownTimeout bounds how long the servers may take to finish
// their requests once the sidecar is told to stop.
const sidecarShutdownTimeout = 5 * time.Second

// serveUntilDone runs the servers until ctx is done, then shuts them down and
// returns nil. A server that stops on its own ends the others and is returned
// as an error.
func serveUntilDone(ctx context.Context, servers ...*http.Server) error {
	serverErr := make(chan error, len(servers))
	for _, srv := range servers {
		go func(srv *http.Server) {
			serverErr <- srv.ListenAndServe()
		}(srv)
	}

	var failed error
	select {
	case failed = <-serverErr:
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), sidecarShutdownTimeout)
	defer cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(shutdownCtx)
	}
	if failed != nil && !errors.Is(failed, http.ErrServerClosed) {
		return failed
	}
	return nil
}

// Controller serves the sidecar's endpoints: bucket DNS, probes and the
// sidecar API. It no longer rewrites config.env: the pod gets the
// configuration the Operator rendered for its revision (fork note 27).
type Controller struct {
	kubeClient       *kubernetes.Clientset
	controllerClient *clientset.Clientset
	tenantName       string
	namespace        string
	ws               *http.Server
	probeServer      *http.Server
	sidecar          *http.Server
}

// NewSideCarController returns an instance of Controller with the provided clients
func NewSideCarController(kubeClient *kubernetes.Clientset, controllerClient *clientset.Clientset, namespace string, tenantName string) *Controller {
	return &Controller{
		kubeClient:       kubeClient,
		controllerClient: controllerClient,
		tenantName:       tenantName,
		namespace:        namespace,
	}
}
