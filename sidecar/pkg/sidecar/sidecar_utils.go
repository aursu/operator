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
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/minio/operator/pkg/configuration"
	"github.com/minio/operator/sidecar/pkg/common"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	clientset "github.com/minio/operator/pkg/client/clientset/versioned"
	minioInformers "github.com/minio/operator/pkg/client/informers/externalversions"
	v22 "github.com/minio/operator/pkg/client/informers/externalversions/minio.min.io/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/informers"
	coreinformers "k8s.io/client-go/informers/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
)

func init() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)
}

// StartSideCar instantiates kube clients and starts the side-car controller
func StartSideCar(tenantName string, secretName string) {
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

	controller := NewSideCarController(kubeClient, controllerClient, namespace, tenantName, secretName)
	controller.ws = configureWebhookServer(controller)
	controller.probeServer = configureProbesServer(tenant)
	controller.sidecar = configureSidecarServer(controller)

	stopControllerCh := make(chan struct{})

	defer close(stopControllerCh)
	err = controller.Run(stopControllerCh)
	if err != nil {
		klog.Fatal(err)
	}

	go func() {
		if err = controller.ws.ListenAndServe(); err != nil {
			// if the web server exits,
			klog.Error(err)
			close(stopControllerCh)
		}
	}()

	go func() {
		if err = controller.probeServer.ListenAndServe(); err != nil {
			// if the web server exits,
			klog.Error(err)
			close(stopControllerCh)
		}
	}()

	go func() {
		if err = controller.sidecar.ListenAndServe(); err != nil {
			// if the web server exits,
			klog.Error(err)
			close(stopControllerCh)
		}
	}()

	<-stopControllerCh
}

// Controller is the controller holding the informers used to monitor args and tenant structure
type Controller struct {
	kubeClient         *kubernetes.Clientset
	controllerClient   *clientset.Clientset
	tenantName         string
	secretName         string
	minInformerFactory minioInformers.SharedInformerFactory
	secretInformer     coreinformers.SecretInformer
	tenantInformer     v22.TenantInformer
	namespace          string
	informerFactory    informers.SharedInformerFactory
	ws                 *http.Server
	probeServer        *http.Server
	sidecar            *http.Server
	// configMu serializes rebuildConfig (see there).
	configMu sync.Mutex
}

// NewSideCarController returns an instance of Controller with the provided clients
func NewSideCarController(kubeClient *kubernetes.Clientset, controllerClient *clientset.Clientset, namespace string, tenantName string, secretName string) *Controller {
	factory := informers.NewSharedInformerFactoryWithOptions(kubeClient, time.Hour*1, informers.WithNamespace(namespace))
	secretInformer := factory.Core().V1().Secrets()

	minioInformerFactory := minioInformers.NewSharedInformerFactoryWithOptions(controllerClient, time.Hour*1, minioInformers.WithNamespace(namespace))
	tenantInformer := minioInformerFactory.Minio().V2().Tenants()

	c := &Controller{
		kubeClient:         kubeClient,
		controllerClient:   controllerClient,
		tenantName:         tenantName,
		namespace:          namespace,
		secretName:         secretName,
		minInformerFactory: minioInformerFactory,
		informerFactory:    factory,
		tenantInformer:     tenantInformer,
		secretInformer:     secretInformer,
	}

	_, err := tenantInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldTenant := oldObj.(*v2.Tenant)
			newTenant := newObj.(*v2.Tenant)
			if newTenant.ResourceVersion == oldTenant.ResourceVersion {
				// Periodic resync will send update events for all known Tenants.
				// Two different versions of the same Tenant will always have different RVs.
				return
			}
			c.rebuildConfig()
		},
	})
	if err != nil {
		log.Println("could not add event handler for tenant informer", err)
		return nil
	}

	_, err = secretInformer.Informer().AddEventHandler(cache.ResourceEventHandlerDetailedFuncs{
		// A Secret created after the tenant referred to it (External Secrets, for
		// one, creates it later): running pods must get its value too. Secrets
		// listed at start-up are skipped; the init container built config.env
		// from them already.
		AddFunc: func(obj interface{}, isInInitialList bool) {
			if isInInitialList {
				return
			}
			c.regenCfgForReferencedSecret(obj.(*corev1.Secret).Name)
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldSecret := oldObj.(*corev1.Secret)
			newSecret := newObj.(*corev1.Secret)
			if newSecret.ResourceVersion == oldSecret.ResourceVersion {
				// Periodic resync will send update events for all known Tenants.
				// Two different versions of the same Tenant will always have different RVs.
				return
			}
			if oldSecret.Name == secretName {
				log.Printf("Config secret '%s' sync", secretName)
				c.rebuildConfig()
				return
			}
			// A Secret that a tenant.spec.env variable takes its value from: config.env
			// carries the value, so it is rebuilt. MinIO reads config.env when it starts.
			c.regenCfgForReferencedSecret(newSecret.Name)
		},
	})
	if err != nil {
		log.Println("could not add event handler for secret informer", err)
		return nil
	}

	return c
}

// regenCfgForReferencedSecret rebuilds config.env when the Secret secretName is one that
// tenant.spec.env takes a value from.
func (c *Controller) regenCfgForReferencedSecret(secretName string) {
	tenant, err := c.tenantInformer.Lister().Tenants(c.namespace).Get(c.tenantName)
	if err != nil {
		log.Println("could not get tenant", err)
		return
	}
	if _, ok := configuration.ReferencedSecrets(tenant)[secretName]; !ok {
		return
	}
	log.Printf("Secret '%s' referenced by the tenant env changed", secretName)
	c.rebuildConfig()
}

// rebuildConfig builds config.env from the tenant and its configuration secret and writes it.
// Both are read from the informers' caches under configMu: the tenant and the Secret
// informers call it from their own goroutines, and an informer updates its cache before it
// calls a handler, so the file written last is built from the newest state of both.
// When a tenant env reference cannot be resolved the file is not written: MinIO keeps the
// last good configuration, and the init container stops a new pod (validator).
func (c *Controller) rebuildConfig() {
	c.configMu.Lock()
	defer c.configMu.Unlock()

	tenant, err := c.tenantInformer.Lister().Tenants(c.namespace).Get(c.tenantName)
	if err != nil {
		log.Println("could not get tenant", err)
		return
	}
	// The cache's object is shared: EnsureDefaults works on a copy.
	tenant = tenant.DeepCopy()
	tenant.EnsureDefaults()

	secrets := c.secretInformer.Lister().Secrets(c.namespace)
	configSecret, err := secrets.Get(tenant.Spec.Configuration.Name)
	if err != nil {
		log.Println("could not get secret", err)
		return
	}

	fileContents, rootUserFound, rootPwdFound, err := configuration.GetFullTenantConfig(tenant, configSecret, secrets.Get)
	if err != nil {
		log.Println(err)
		log.Println("config.env not updated")
		return
	}

	if !rootUserFound || !rootPwdFound {
		log.Println("Missing root credentials in the configuration.")
		log.Println("MinIO won't start")
		os.Exit(1)
	}

	if err := common.WriteConfigFile(v2.CfgFile, fileContents); err != nil {
		log.Println(err)
	}
}

// Run starts the informers
func (c *Controller) Run(stopCh chan struct{}) error {
	// Starts all the shared minioInformers that have been created by the factory so far.
	go c.minInformerFactory.Start(stopCh)
	go c.informerFactory.Start(stopCh)

	// wait for the initial synchronization of the local cache.
	if !cache.WaitForCacheSync(stopCh, c.tenantInformer.Informer().HasSynced, c.secretInformer.Informer().HasSynced) {
		return fmt.Errorf("failed to sync")
	}
	return nil
}
