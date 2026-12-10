// Copyright (C) 2020-2023 MinIO, Inc.
//
// This code is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License, version 3,
// as published by the Free Software Foundation.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License, version 3,
// along with this program.  If not, see <http://www.gnu.org/licenses/>

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	kubeinformers "k8s.io/client-go/informers"
	appsinformers "k8s.io/client-go/informers/apps/v1"

	"github.com/minio/operator/pkg/utils"

	xcerts "github.com/minio/pkg/certs"

	"github.com/minio/minio-go/v7/pkg/set"
	"github.com/minio/operator/pkg/controller/certificates"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/klog/v2"

	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"

	"golang.org/x/time/rate"

	// Workaround for auth import issues refer https://github.com/minio/operator/issues/283
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	promclientset "github.com/prometheus-operator/prometheus-operator/pkg/client/versioned"

	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	queue "k8s.io/client-go/util/workqueue"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	clientset "github.com/minio/operator/pkg/client/clientset/versioned"
	minioscheme "github.com/minio/operator/pkg/client/clientset/versioned/scheme"
	informers "github.com/minio/operator/pkg/client/informers/externalversions/minio.min.io/v2"
	stsInformers "github.com/minio/operator/pkg/client/informers/externalversions/sts.min.io/v1beta1"
	listers "github.com/minio/operator/pkg/client/listers/minio.min.io/v2"
	"github.com/minio/operator/pkg/resources/statefulsets"
	"github.com/minio/operator/pkg/restarts"
)

const (
	controllerAgentName = "minio-operator"
	// ErrResourceExists is used as part of the Event 'reason' when a Tenant fails
	// to sync due to a StatefulSet of the same name already existing.
	ErrResourceExists = "ErrResourceExists"
	// MessageResourceExists is the message used for Events when a Tenant
	// fails to sync due to a StatefulSet already existing
	MessageResourceExists = "Resource %q already exists and is not managed by MinIO Operator"
)

// Standard Events for Tenant
const (
	UsersCreationFailedReason   = "UsersCreationFailed"
	WaitingMinIOIsHealthyReason = "WaitingMinIOIsHealthy"
)

// Standard Status messages for Tenant
const (
	StatusInitialized                = "Initialized"
	StatusProvisioningCIService      = "Provisioning MinIO Cluster IP Service"
	StatusProvisioningHLService      = "Provisioning MinIO Headless Service"
	StatusProvisioningStatefulSet    = "Provisioning MinIO Statefulset"
	StatusProvisioningConsoleService = "Provisioning Console Service"
	StatusProvisioningKESStatefulSet = "Provisioning KES StatefulSet"
	StatusProvisioningInitialUsers   = "Provisioning initial users"
	StatusWaitingMinIOIsHealthy      = "Waiting for Tenant to be healthy"
	StatusProvisioningDefaultBuckets = "Provisioning default buckets"
	StatusWaitingMinIOCert           = "Waiting for MinIO TLS Certificate"
	StatusWaitingMinIOClientCert     = "Waiting for MinIO TLS Client Certificate"
	StatusWaitingKESCert             = "Waiting for KES TLS Certificate"
	StatusUpdatingMinIOVersion       = "Updating MinIO Version"
	StatusUpdatingKES                = "Updating KES"
	StatusNotOwned                   = "Statefulset not controlled by operator"
	StatusFailedAlreadyExists        = "Another MinIO Tenant already exists in the namespace"
	StatusTenantCredentialsNotSet    = "Tenant credentials are not set properly"
	StatusInconsistentMinIOVersions  = "Different versions across MinIO Pools"
	StatusRestartingMinIO            = "Restarting MinIO"
	StatusDecommissioningNotAllowed  = "Pool Decommissioning Not Allowed"
)

// ErrMinIONotReady is the error returned when MinIO is not Ready
var ErrMinIONotReady = fmt.Errorf("MinIO is not ready")

// ErrMinIORestarting is the error returned when MinIO is restarting
var ErrMinIORestarting = fmt.Errorf("MinIO is restarting")

// Controller struct watches the Kubernetes API for changes to Tenant resources
type Controller struct {
	// podName is the identifier of this instance
	podName string
	// namespacesToWatch restricts the action of the opreator to a list of namespaces
	namespacesToWatch set.StringSet
	// k8sClient is a kubernetes client
	k8sClient client.Client
	// kubeClientSet is a standard kubernetes clientset
	kubeClientSet kubernetes.Interface
	// minioClientSet is a clientset for our own API group
	minioClientSet clientset.Interface
	// promClient is a clientset for Prometheus service monitor
	promClient promclientset.Interface
	// statefulSetLister is able to list/get StatefulSets from a shared
	// informer's store.
	statefulSetLister appslisters.StatefulSetLister
	// statefulSetListerSynced returns true if the StatefulSet shared informer
	// has synced at least once.
	statefulSetListerSynced cache.InformerSynced
	// secretLister returns list/get secrets from a shared informer
	secretLister corelisters.SecretLister
	// secretListerSynced returns true if Secret shared informer has synced at least once
	secretListerSynced cache.InformerSynced
	// deploymentLister is able to list/get Deployments from a shared
	// informer's store.
	deploymentLister appslisters.DeploymentLister
	// deploymentListerSynced returns true if the Deployment shared informer
	// has synced at least once.
	deploymentListerSynced cache.InformerSynced
	// tenantLister lists the Tenants from the shared informer's store
	tenantLister listers.TenantLister
	// tenantsSynced returns true if the StatefulSet shared informer
	// has synced at least once.
	tenantsSynced cache.InformerSynced
	// serviceLister is able to list/get Services from a shared informer's
	// store.
	serviceLister corelisters.ServiceLister
	// serviceListerSynced returns true if the Service shared informer
	// has synced at least once.
	serviceListerSynced cache.InformerSynced
	// queue is a rate limited work queue. This is used to queue work to be
	// processed instead of performing it as soon as a change happens. This
	// means we can ensure we only process a fixed amount of resources at a
	// time, and makes it easy to ensure we are never processing the same item
	// simultaneously in two different workers.
	workqueue queue.RateLimitingInterface
	// recorder is an event recorder for recording Event resources to the
	// Kubernetes API.
	recorder record.EventRecorder

	// Use a go template to render the hosts string
	hostsTemplate string

	// currently running operator version
	operatorVersion string

	// HTTP Upgrade server instance

	// STS API server instance
	sts *http.Server

	// Client transport
	transport *http.Transport

	// monitor pods in the cluster to update the health information
	podInformer cache.SharedIndexInformer

	// restartExpectations remember the pods deleted for a restart until the
	// pod informer has seen them go (fork note 22)
	restartExpectations *restarts.Expectations
	// revisionLister serves the ControllerRevisions of the pool StatefulSets
	// (fork note 45); nil in tests that do not set it.
	revisionLister       appslisters.ControllerRevisionLister
	revisionListerSynced cache.InformerSynced
	// dryRuns remembers the result of the server-side dry-run update of a
	// pool StatefulSet (fork note 45).
	dryRuns *dryRunCache
	// tenantSecrets is the cache of the metadata of every Secret (the tenant
	// Secret informer): whether a rendered configuration Secret exists, and
	// which ones the garbage collection looks at, without an API call per
	// sync (fork note 44). nil in tests that do not set it.
	tenantSecrets cache.Indexer
	// renderedCredentials caches the parsed configuration of rendered
	// Secrets for getTenantCredentials (fork note 46).
	renderedCredentials *credentialsCache

	// healthCheckQueue is a rate limited work queue. This is used to queue work to be
	// processed instead of performing it as soon as a change happens. This
	// means we can ensure we only process a fixed amount of resources at a
	// time, and makes it easy to ensure we are never processing the same item
	// simultaneously in two different workers.
	healthCheckQueue queue.RateLimitingInterface

	// policyBindingListerSynced returns true if the PolicyBinding shared informer
	// has synced at least once.
	policyBindingListerSynced cache.InformerSynced
}

// EventType is Event type to handle
type EventType int

// Possible values of EventType
const (
	STSServerNotification EventType = iota
)

// EventNotification - structure to send messages through a channel regarding a error event to be handled
type EventNotification struct {
	// Err the error to handle if any, null when is just a message
	Err error
	// Type the event type to handle
	Type EventType
}

// NewController returns a new Operator Controller
func NewController(
	podName string,
	namespacesToWatch set.StringSet,
	kubeClientSet kubernetes.Interface,
	k8sClient client.Client,
	minioClientSet clientset.Interface,
	promClient promclientset.Interface,
	hostsTemplate,
	operatorVersion string,
	kubeInformerFactory kubeinformers.SharedInformerFactory,
	tenantInformer informers.TenantInformer,
	policyBindingInformer stsInformers.PolicyBindingInformer,
	kubeInformerFactoryInOperatorNamespace kubeinformers.SharedInformerFactory,
	tenantSecretInformer cache.SharedIndexInformer,
	revisionInformer appsinformers.ControllerRevisionInformer,
) *Controller {
	statefulSetInformer := kubeInformerFactory.Apps().V1().StatefulSets()
	deploymentInformer := kubeInformerFactory.Apps().V1().Deployments()
	serviceInformer := kubeInformerFactory.Core().V1().Services()
	secretInformer := kubeInformerFactoryInOperatorNamespace.Core().V1().Secrets()

	// Create event broadcaster
	// Add minio-controller types to the default Kubernetes Scheme so Events can be
	// logged for minio-controller types.
	minioscheme.AddToScheme(scheme.Scheme) //nolint:errcheck
	klog.V(4).Info("Creating event broadcaster")
	eventBroadcaster := record.NewBroadcaster()
	eventBroadcaster.StartLogging(klog.Infof)
	eventBroadcaster.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: kubeClientSet.CoreV1().Events("")})
	recorder := eventBroadcaster.NewRecorder(scheme.Scheme, corev1.EventSource{Component: controllerAgentName})

	// Create PodInformer for Tenant Pods
	labelSelectorString := miniov2.TenantLabel // "<key>" -> "Key exists"
	if _, err := labels.Parse(labelSelectorString); err != nil {
		klog.Errorf("bad label: %s for podInformer", labelSelectorString)
		labelSelectorString = "" // falback value
	}

	podInformer := utils.NewPodInformer(kubeClientSet, labelSelectorString)

	controller := &Controller{
		podName:                   podName,
		namespacesToWatch:         namespacesToWatch,
		kubeClientSet:             kubeClientSet,
		k8sClient:                 k8sClient,
		minioClientSet:            minioClientSet,
		promClient:                promClient,
		statefulSetLister:         statefulSetInformer.Lister(),
		statefulSetListerSynced:   statefulSetInformer.Informer().HasSynced,
		podInformer:               podInformer,
		restartExpectations:       restarts.NewExpectations(restarts.DefaultExpectationsTTL),
		revisionLister:            revisionInformer.Lister(),
		revisionListerSynced:      revisionInformer.Informer().HasSynced,
		dryRuns:                   newDryRunCache(),
		renderedCredentials:       &credentialsCache{},
		deploymentLister:          deploymentInformer.Lister(),
		deploymentListerSynced:    deploymentInformer.Informer().HasSynced,
		tenantsSynced:             tenantInformer.Informer().HasSynced,
		serviceLister:             serviceInformer.Lister(),
		serviceListerSynced:       serviceInformer.Informer().HasSynced,
		secretLister:              secretInformer.Lister(),
		secretListerSynced:        secretInformer.Informer().HasSynced,
		workqueue:                 queue.NewRateLimitingQueueWithConfig(MinIOControllerRateLimiter(), queue.RateLimitingQueueConfig{Name: "Tenants"}),
		healthCheckQueue:          queue.NewRateLimitingQueueWithConfig(MinIOControllerRateLimiter(), queue.RateLimitingQueueConfig{Name: "TenantsHealth"}),
		recorder:                  recorder,
		hostsTemplate:             hostsTemplate,
		operatorVersion:           operatorVersion,
		policyBindingListerSynced: policyBindingInformer.Informer().HasSynced,
		tenantLister:              tenantInformer.Lister(),
	}

	// Initialize operator HTTP upgrade server handlers

	// Initialize STS API server handlers
	controller.sts = configureSTSServer(controller)

	klog.Info("Setting up event handlers")
	// Set up an event handler for when Tenant resources change
	tenantInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: controller.enqueueTenant,
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldTenant := oldObj.(*miniov2.Tenant)
			newTenant := newObj.(*miniov2.Tenant)
			if newTenant.ResourceVersion == oldTenant.ResourceVersion {
				// Periodic resync will send update events for all known Tenants.
				// Two different versions of the same Tenant will always have different RVs.
				return
			}
			controller.enqueueTenant(newObj)
		},
		// Enqueue tenant to perform some delete handling actions
		// during reconciliation
		DeleteFunc: controller.enqueueTenant,
	})

	// Set up an event handler for when StatefulSet resources change. This
	// handler will lookup the owner of the given StatefulSet, and if it is
	// owned by a Tenant resource will enqueue that Tenant resource for
	// processing. This way, we don't need to implement custom logic for
	// handling StatefulSet resources. More info on this pattern:
	// https://github.com/kubernetes/community/blob/master/contributors/devel/sig-api-machinery/controllers.md
	statefulSetInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: controller.handleObject,
		UpdateFunc: func(oldObj, newObj interface{}) {
			newDepl := newObj.(*appsv1.StatefulSet)
			oldDepl := oldObj.(*appsv1.StatefulSet)
			if newDepl.ResourceVersion == oldDepl.ResourceVersion {
				// Periodic resync will send update events for all known StatefulSet.
				// Two different versions of the same StatefulSet will always have different RVs.
				return
			}
			controller.handleObject(newObj)
		},
		DeleteFunc: controller.handleObject,
	})

	deploymentInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: controller.handleObject,
		UpdateFunc: func(oldObj, newObj interface{}) {
			newDepl := newObj.(*appsv1.Deployment)
			oldDepl := oldObj.(*appsv1.Deployment)
			if newDepl.ResourceVersion == oldDepl.ResourceVersion {
				// Periodic resync will send update events for all known Deployments.
				// Two different versions of the same Deployments will always have different RVs.
				return
			}
			controller.handleObject(newObj)
		},
		DeleteFunc: controller.handleObject,
	})

	podInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: controller.handlePodChange,
		UpdateFunc: func(oldObj, newObj interface{}) {
			newPod := newObj.(*corev1.Pod)
			oldPod := oldObj.(*corev1.Pod)
			// Ignore Pod changes if same ResourceVersion
			if newPod.ResourceVersion == oldPod.ResourceVersion {
				return
			}
			controller.handlePodChange(newObj)
		},
		DeleteFunc: func(obj interface{}) {
			controller.observePodDeletion(obj)
			controller.handlePodChange(obj)
		},
	})

	secretInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			controller.handleSecret(obj, nil)
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			newSecret := newObj.(*corev1.Secret)
			oldSecret := oldObj.(*corev1.Secret)
			if newSecret.ResourceVersion == oldSecret.ResourceVersion {
				// Periodic resync will send update events for all known Deployments.
				// Two different versions of the same secret will always have different RVs.
				return
			}
			controller.handleSecret(newObj, oldObj)
		},
	})

	// A change of a Secret a tenant renders its configuration from (fork note 27)
	tenantSecretInformer.AddEventHandler(controller.tenantSecretHandlers())
	controller.tenantSecrets = tenantSecretInformer.GetIndexer()

	return controller
}

// StartPodInformer runs PodInformer
func (c *Controller) StartPodInformer(ctx context.Context) {
	c.podInformer.Run(ctx.Done())
}

// startSTSAPIServer starts the STS API server and notifies its stop via notificationChannel
func (c *Controller) startSTSAPIServer(ctx context.Context, notificationChannel chan<- *EventNotification) {
	klog.Infof("Starting STS API server")

	publicCertPath, privateKeyPath := c.waitSTSTLSCert()
	certsManager, err := xcerts.NewManager(ctx, publicCertPath, privateKeyPath, LoadX509KeyPair)
	if err != nil {
		klog.Errorf("HTTPS STS API server failed to load certificate: %v", err)
		notificationChannel <- &EventNotification{
			Type: STSServerNotification,
			Err:  err,
		}
	}
	serverCertsManager = certsManager
	c.sts.TLSConfig = c.createTLSConfig(serverCertsManager)

	if err := c.sts.ListenAndServeTLS("", ""); !errors.Is(err, http.ErrServerClosed) {
		// only notify on server failure, on http.ErrServerClosed the channel should be already closed
		notificationChannel <- &EventNotification{
			Type: STSServerNotification,
			Err:  err,
		}
	}
}

// leaderRun start the Controller and the API's
// When a new leader is elected this function is ran in the pod
func leaderRun(ctx context.Context, c *Controller, threadiness int, notificationChannel chan *EventNotification) {
	// Start the informer factories to begin populating the informer caches
	klog.Info("Starting Tenant controller")

	// The pods too: a sync that sees no pods takes every pod for restarted.
	// It would write a pending change past its preconditions and its
	// pre-pull, and delete the rendered configuration the pods still mount.
	go c.StartPodInformer(ctx)

	// Wait for the caches to be synced before starting workers
	klog.Info("Waiting for informer caches to sync")
	if ok := cache.WaitForCacheSync(ctx.Done(), c.statefulSetListerSynced, c.deploymentListerSynced, c.tenantsSynced, c.policyBindingListerSynced, c.secretListerSynced, c.podInformer.HasSynced, c.revisionListerSynced); !ok {
		panic("failed to wait for caches to sync")
	}

	// Launch two workers to process Job resources
	for i := 0; i < threadiness; i++ {
		go wait.Until(c.runWorker, time.Second, ctx.Done())
	}

	// Launch a single worker for Health Check reacting to Pod Changes
	go wait.Until(c.runHealthCheckWorker, time.Second, ctx.Done())

	// Launch a goroutine to monitor all Tenants
	go c.recurrentTenantStatusMonitor(ctx)

	// 2) we need to make sure we have STS API certificates (if enabled)
	if IsSTSEnabled() {
		go func() {
			if IsSTSAutocertEnabled() {
				klog.Infof("STS Autocert is enabled, starting API certificate setup.")
				c.generateSTSTLSCert()
			} else {
				klog.Infof("STS Autocert is disabled, skipping certificate generation.")
			}
		}()
	}

	for {
		select {
		case oerr := <-notificationChannel:
			if oerr != nil && !errors.Is(oerr.Err, http.ErrServerClosed) {
				klog.Errorf("STS API Server stopped: %v, going to restart", oerr.Err)
				go c.startSTSAPIServer(ctx, notificationChannel)
			}
		case <-ctx.Done():
			return
		}
	}
}

// Start will set up the event handlers for types we are interested in, as well
// as syncing informer caches and starting workers. It will block until stopCh
// is closed, at which point it will shutdown the workqueue and wait for
// workers to finish processing their current work items.
func (c *Controller) Start(ctx context.Context, cancel context.CancelFunc, threadiness int) error {
	leaseLockName := "minio-operator-lock"
	leaseLockNamespace := miniov2.GetNSFromFile()

	// notificationChannel is a channel to notify errors or events
	notificationChannel := make(chan *EventNotification)
	defer close(notificationChannel)

	// Request kubernetes version from Kube ApiServer
	apiCsrVersion := certificates.GetCertificatesAPIVersion(c.kubeClientSet)
	klog.Infof("Using Kubernetes CSR Version: %s", apiCsrVersion)

	// we use the Lease lock type since edits to Leases are less common
	// and fewer objects in the cluster watch "all Leases".
	lock, err := resourcelock.New(
		resourcelock.LeasesResourceLock,
		leaseLockNamespace,
		leaseLockName,
		c.kubeClientSet.CoreV1(),
		c.kubeClientSet.CoordinationV1(),
		resourcelock.ResourceLockConfig{
			Identity: c.podName,
		},
	)
	if err != nil {
		panic(err.Error())
	}

	if IsSTSEnabled() {
		// runSTS starts the STS API even if the pod is not the leader
		klog.Info("Waiting for STS API to start")
		go c.startSTSAPIServer(ctx, notificationChannel)
	} else {
		klog.Info("STS Api server is not enabled, not starting")
	}

	// start the leader election code loop
	leaderelection.RunOrDie(ctx, leaderelection.LeaderElectionConfig{
		Lock: lock,
		// IMPORTANT: you MUST ensure that any code you have that
		// is protected by the lease must terminate **before**
		// you call cancel. Otherwise, you could have a background
		// loop still running and another process could
		// get elected before your background loop finished, violating
		// the stated goal of the lease.
		ReleaseOnCancel: true,
		LeaseDuration:   60 * time.Second,
		RenewDeadline:   15 * time.Second,
		RetryPeriod:     5 * time.Second,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(ctx context.Context) {
				// start the controller + API code
				leaderRun(ctx, c, threadiness, notificationChannel)
			},
			OnStoppedLeading: func() {
				klog.Infof("leader lost, removing any leader labels that I '%s' might have", c.podName)
				p := []patchAnnotation{{
					Op:   "remove",
					Path: "/metadata/labels/operator",
				}}

				payloadBytes, err := json.Marshal(p)
				if err != nil {
					klog.Errorf("failed to marshal patch: %#v", err)
				} else {
					c.kubeClientSet.CoreV1().Pods(leaseLockNamespace).Patch(ctx, c.podName, types.JSONPatchType, payloadBytes, metav1.PatchOptions{})
				}
				cancel()
			},
			OnNewLeader: func(identity string) {
				// we're notified when new leader elected
				if identity == c.podName {
					klog.Infof("%s: I am the leader, applying leader labels on myself", c.podName)
					// Patch this pod so the main service uses it
					p := []patchAnnotation{{
						Op:    "add",
						Path:  "/metadata/labels/operator",
						Value: "leader",
					}}

					payloadBytes, err := json.Marshal(p)
					if err != nil {
						klog.Errorf("failed to marshal patch: %#v", err)
					} else {
						_, err = c.kubeClientSet.CoreV1().Pods(leaseLockNamespace).Patch(ctx, c.podName, types.JSONPatchType, payloadBytes, metav1.PatchOptions{})
						if err != nil {
							klog.Errorf("failed to patch operator leader pod: %+v", err)
						}
					}
				} else {
					klog.Infof("%s: is the leader, removing any leader labels that I '%s' might have", identity, c.podName)
					// Patch this pod so the main service uses it
					p := []patchAnnotation{{
						Op:   "remove",
						Path: "/metadata/labels/operator",
					}}

					payloadBytes, err := json.Marshal(p)
					if err != nil {
						klog.Errorf("failed to marshal patch: %#v", err)
					} else {
						c.kubeClientSet.CoreV1().Pods(leaseLockNamespace).Patch(ctx, c.podName, types.JSONPatchType, payloadBytes, metav1.PatchOptions{})
					}
				}
			},
		},
	})
	return nil
}

// Stop is called to shut down the controller
func (c *Controller) Stop() {
	klog.Info("Stopping the minio controller webservers")
	// Wait upto 5 secs and terminate all connections.
	tctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = c.sts.Shutdown(tctx)
	cancel()

	klog.Info("Stopping the minio controller")
	c.workqueue.ShutDown()
	c.healthCheckQueue.ShutDown()
}

// runWorker is a long-running function that will continually call the
// processNextWorkItem function in order to read and process a message on the
// workqueue.
func (c *Controller) runWorker() {
	defer runtime.HandleCrash()
	for processNextItem(c.workqueue, c.syncHandler) {
	}
}

// runHealthCheckWorker is a long-running function that will continually call the
// processNextWorkItem function in order to read and process a message on the
// healthCheckQueue.
func (c *Controller) runHealthCheckWorker() {
	defer runtime.HandleCrash()
	for processNextItem(c.healthCheckQueue, c.syncHealthCheckHandler) {
	}
}

const slashSeparator = "/"

func key2NamespaceName(key string) (namespace, name string) {
	key = strings.TrimPrefix(key, slashSeparator)
	m := strings.Index(key, slashSeparator)
	if m < 0 {
		return "", key
	}
	return key[:m], key[m+len(slashSeparator):]
}

// syncHandler compares the actual state with the desired, and attempts to
// converge the two. It then updates the Status block of the Tenant resource
// with the current status of the resource.
func (c *Controller) syncHandler(key string) (Result, error) {
	ctx := context.Background()
	cOpts := metav1.CreateOptions{}
	uOpts := metav1.UpdateOptions{}

	// Convert the namespace/name string into a distinct namespace and name
	if key == "" {
		runtime.HandleError(fmt.Errorf("Invalid resource key: %s", key))
		return WrapResult(Result{}, nil)
	}

	namespace, tenantName := key2NamespaceName(key)

	// Get the Tenant resource with this namespace/name
	tenant, err := c.minioClientSet.MinioV2().Tenants(namespace).Get(context.Background(), tenantName, metav1.GetOptions{})
	if err != nil {
		// The Tenant resource may no longer exist, in which case we stop processing.
		if k8serrors.IsNotFound(err) {
			runtime.HandleError(fmt.Errorf("Tenant '%s' in work queue no longer exists", key))
			// Try to delete PrometheusConfig.
			// Can't use the tenant. That's nil for sure
			err = c.deletePrometheusAddlConfig(ctx, &miniov2.Tenant{
				ObjectMeta: metav1.ObjectMeta{
					Name:      tenantName,
					Namespace: namespace,
				},
			})
			if err != nil {
				// Just output the error. Will not retry.
				runtime.HandleError(fmt.Errorf("DeletePrometheusAddlConfig '%s/%s' error:%s", namespace, tenantName, err.Error()))
			}
			return WrapResult(Result{}, nil)
		}
		// will retry after 5sec
		return WrapResult(Result{RequeueAfter: time.Second * 5}, nil)
	}
	// Check if the Tenant is marked to be deleted
	// Shouldn't create resources when marked for deletion
	if !tenant.DeletionTimestamp.IsZero() {
		runtime.HandleError(fmt.Errorf("Tenant '%s' is marked for deletion, skipping", key))
		return WrapResult(Result{}, nil)
	}

	// Check the Sync Version to see if the tenant needs upgrade
	if tenant, err = c.checkForUpgrades(ctx, tenant); err != nil {
		return WrapResult(Result{}, err)
	}

	// Set any required default values and init Global variables
	nsName := types.NamespacedName{Namespace: namespace, Name: tenantName}

	// get combined configurations (tenant.env and tenant.Configuration) for tenant
	tenantConfiguration, err := c.getTenantCredentials(ctx, tenant)
	// No root credentials: a tenant with no configuration rendered so far
	// whose configuration Secret does not carry them. The configuration
	// below says in the status what is missing; when it renders, they are
	// read again, from it.
	missingCredentials := errors.Is(err, ErrEmptyRootCredentials)
	if err != nil && !missingCredentials {
		if k8serrors.IsNotFound(err) {
			// if secret is not found, send event
			c.recorder.Event(tenant, corev1.EventTypeWarning, "NotFound", err.Error())
		}
		return WrapResult(Result{}, err)
	}
	// Check if we are decommissioning a pool before we ensure defaults, as that would populate a defaulted pool name
	// (it calls the tenant: not without credentials)
	// poolsRemoved: pools removed from the spec, deleted once the remaining
	// servers run without them (Operator-driven restarts)
	var poolsRemoved []string
	if !missingCredentials {
		tenant, poolsRemoved, err = c.checkForPoolDecommission(ctx, key, tenant, tenantConfiguration)
		if err != nil {
			return WrapResult(Result{}, err)
		}
	}

	tenant.EnsureDefaults()

	// Validate the MinIO Tenant
	if err = tenant.Validate(); err != nil {
		klog.V(2).Info(err.Error())
		var err2 error
		if _, err2 = c.updateTenantStatus(ctx, tenant, err.Error(), 0); err2 != nil {
			klog.V(2).Info(err2.Error())
		}
		// return nil so we don't re-queue this work item
		return WrapResult(Result{}, nil)
	}

	// The configuration of the servers: rendered into a Secret of its own, a
	// change of the tenant's Secrets only when confirmed (fork note 27)
	tenantConfig, err := c.syncConfiguration(ctx, tenant)
	if errors.Is(err, errConfigurationNotRendered) {
		if missingCredentials {
			c.missingCredentials(ctx, tenant)
		}
		// a change of the Tenant or of its Secrets syncs it again
		return WrapResult(Result{}, nil)
	}
	if errors.Is(err, errTenantChanged) {
		return WrapResult(Result{RequeueAfter: time.Second}, nil)
	}
	if err != nil {
		return WrapResult(Result{}, err)
	}
	if missingCredentials {
		// from the configuration just rendered
		if tenantConfiguration, err = c.getTenantCredentials(ctx, tenant); err != nil {
			if errors.Is(err, ErrEmptyRootCredentials) {
				c.missingCredentials(ctx, tenant)
				return WrapResult(Result{}, nil)
			}
			return WrapResult(Result{}, err)
		}
	}

	// AutoCertEnabled verification is used to manage the tenant migration between v1 and v2
	// Previous behavior was that AutoCert is disabled by default if RequestAutoCert is nil
	// New behavior is that AutoCert is enabled by default if RequestAutoCert is nil
	// In the future this support will be dropped
	if tenant.Status.Certificates.AutoCertEnabled == nil {
		autoCertEnabled := true
		if tenant.Spec.RequestAutoCert == nil && tenant.APIVersion != "" {
			// If we get certificate signing requests for MinIO is safe to assume the Tenant v1 was deployed using AutoCert
			// otherwise AutoCert will be false
			if certificates.GetCertificatesAPIVersion(c.kubeClientSet) == certificates.CSRV1 {
				tenantCSR, err := c.kubeClientSet.CertificatesV1().CertificateSigningRequests().Get(ctx, tenant.MinIOCSRName(), metav1.GetOptions{})
				if err != nil || tenantCSR == nil {
					autoCertEnabled = false
				}
			} else {
				tenantCSR, err := c.kubeClientSet.CertificatesV1beta1().CertificateSigningRequests().Get(ctx, tenant.MinIOCSRName(), metav1.GetOptions{})
				if err != nil || tenantCSR == nil {
					autoCertEnabled = false
				}
			}
		} else {
			autoCertEnabled = tenant.AutoCert()
		}
		if tenant, err = c.updateCertificatesStatus(ctx, tenant, autoCertEnabled); err != nil {
			klog.V(2).Info(err.Error())
		}
	}

	// Custom certificates
	if customCertificates, err := c.getCustomCertificates(ctx, tenant); err == nil {
		if newTenant, err := c.updateCustomCertificatesStatus(ctx, tenant, customCertificates); err != nil {
			klog.V(2).Info(err.Error())
		} else {
			// Only change tenant if there was no error, otherwise tenant is being deleted
			tenant = newTenant
		}
	} else {
		klog.V(2).Info(err.Error())
	}

	// validate the minio certificates
	err = c.checkMinIOCertificatesStatus(ctx, tenant, nsName)
	if err != nil {
		klog.V(2).Infof("Error when consolidating tenant service: %v", err)
		// will retry after 5sec
		return WrapResult(Result{RequeueAfter: time.Second * 5}, nil)
	}

	// validate services
	// Check MinIO S3 Endpoint Service
	err = c.checkMinIOSvc(ctx, tenant, nsName)
	if err != nil {
		klog.V(2).Infof("error consolidating minio service: %s", err.Error())
		return WrapResult(Result{}, err)
	}

	// Check Console Endpoint Service
	err = c.checkConsoleSvc(ctx, tenant, nsName)
	if err != nil {
		klog.V(2).Infof("error consolidating console service: %s", err.Error())
		return WrapResult(Result{}, err)
	}

	// Check MinIO Headless Service used for internode communication
	err = c.checkMinIOHLSvc(ctx, tenant, nsName)
	if err != nil {
		klog.V(2).Infof("error consolidating headless service: %s", err.Error())
		return WrapResult(Result{}, err)
	}

	// List all MinIO Tenants in this namespace.
	li, err := c.minioClientSet.MinioV2().Tenants(tenant.Namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		return WrapResult(Result{}, err)
	}

	// Only 1 minio tenant per namespace allowed.
	if len(li.Items) > 1 {
		for _, t := range li.Items {
			if t.Status.CurrentState != StatusInitialized {
				if _, err = c.updateTenantStatus(ctx, &t, StatusFailedAlreadyExists, 0); err != nil {
					return WrapResult(Result{}, err)
				}
				// return nil so we don't re-queue this work item
				return WrapResult(Result{}, err)
			}
		}
	}
	// Create Tenant Services Accoutns for Tenant
	err = c.checkAndCreateServiceAccount(ctx, tenant)
	if err != nil {
		return WrapResult(Result{}, err)
	}

	// The admin client served MinIO's in-place update, gone with fork note
	// 33; building one still checks that the root credentials are there.
	if _, err := tenant.NewMinIOAdmin(tenantConfiguration, c.getTransport()); err != nil {
		if _, uerr := c.updateTenantStatus(ctx, tenant, StatusTenantCredentialsNotSet, 0); uerr != nil {
			return WrapResult(Result{}, uerr)
		}
		klog.Errorf("Error initializing minio admin client: %v", err)
		return WrapResult(Result{}, err)
	}

	// For each pool check if there is a stateful set
	var totalAvailableReplicas int32
	var images []string

	err = c.checkKESStatus(ctx, tenant, totalAvailableReplicas, cOpts, uOpts, nsName)
	if err != nil {
		klog.V(2).Infof("Error checking KES state %v", err)
		return WrapResult(Result{}, err)
	}

	s := &tenantSync{key: key, tenant: tenant, credentials: tenantConfiguration, config: tenantConfig, poolsRemoved: poolsRemoved}
	if result, err := c.ensurePools(ctx, s); result != nil {
		return WrapResult(*result, err)
	}
	if result, err := c.initializePools(ctx, s); result != nil {
		return WrapResult(*result, err)
	}
	if result, err := c.waitForPools(ctx, s); result != nil {
		return WrapResult(*result, err)
	}
	tenant, totalAvailableReplicas, images = s.tenant, s.availableReplicas, s.images
	restartsByOperator := tenant.RestartsByOperator()
	expanding := s.expanding

	// With Operator-driven restarts, pools on different images are a restart in
	// progress, resumed from its target, and an image change is a restart like
	// any other (fork note 22).

	// compare all the images across all pools, they should always be the same.
	compareImage := ""
	for i, image := range images {
		if compareImage == "" {
			compareImage = image
		}
		if compareImage != image && !restartsByOperator {
			if _, err = c.updateTenantStatus(ctx, tenant, StatusInconsistentMinIOVersions, totalAvailableReplicas); err != nil {
				return WrapResult(Result{}, err)
			}
			return WrapResult(Result{}, fmt.Errorf("Pool %d is running incorrect image version, all pools are required to be on the same MinIO version. Attempting update of the inconsistent pool", i+1))
		}
	}

	// In loop above we compared all the versions in all pools.
	// So comparing tenant.Spec.Image (version to update to) against one value from images slice is fine.
	ssImages := strings.Split(images[0], ":")
	specImages := strings.Split(tenant.Spec.Image, ":")
	var ssImage string
	var specImage string
	if len(specImages) > 1 {
		specImage = specImages[1]
	}
	if len(ssImages) > 1 {
		ssImage = ssImages[1]
	}
	if specImage != ssImage && tenant.Status.CurrentState != StatusUpdatingMinIOVersion && !restartsByOperator {
		if !tenant.MinIOHealthCheck(c.getTransport()) {
			klog.Infof("%s is not running can't update image online", key)
			return WrapResult(Result{}, ErrMinIONotReady)
		}

		// Images different with the newer state change, continue to verify
		// if upgrade is possible
		tenant, err = c.updateTenantStatus(ctx, tenant, StatusUpdatingMinIOVersion, totalAvailableReplicas)
		if err != nil {
			return WrapResult(Result{}, err)
		}

		// MinIO's in-place update (ServerUpdateV2 from artifacts the
		// Operator served) is gone: the StatefulSet rolls the new image
		// (fork note 33).
		klog.V(4).Infof("Tenant '%s': updating the StatefulSets from %s to %s", tenantName, images[0], tenant.Spec.Image)

		for _, pool := range tenant.Spec.Pools {
			// Now proceed to make the yaml changes for the tenant statefulset.
			ssName := tenant.PoolStatefulsetName(&pool)
			ss := statefulsets.NewPool(&statefulsets.NewPoolArgs{
				Tenant:              tenant,
				SkipEnvVars:         tenantConfig.seeded,
				ConfigurationSecret: tenantConfig.secret,
				Pool:                &pool,
				PoolStatus:          poolStatusOf(tenant, ssName),
				ServiceName:         tenant.MinIOHLServiceName(),
				HostsTemplate:       c.hostsTemplate,
				OperatorVersion:     c.operatorVersion,
			})
			// podManagementPolicy cannot change in place: keep the live one, a new
			// policy is applied by re-creating the StatefulSet (fork note 20). Never
			// write over a StatefulSet that is being deleted: an update without its
			// finalizers would drop the orphan finalizer, and its pods would go with
			// it. The live resourceVersion turns a stale cache into a conflict.
			if live, err := c.statefulSetLister.StatefulSets(tenant.Namespace).Get(ssName); err == nil {
				if live.DeletionTimestamp != nil {
					return WrapResult(Result{RequeueAfter: 2 * time.Second}, nil)
				}
				ss.Spec.PodManagementPolicy = live.Spec.PodManagementPolicy
				ss.ResourceVersion = live.ResourceVersion
				ss.Finalizers = live.Finalizers
			}
			if _, err = c.kubeClientSet.AppsV1().StatefulSets(tenant.Namespace).Update(ctx, ss, uOpts); err != nil {
				return WrapResult(Result{}, err)
			}
			c.recorder.Event(tenant, corev1.EventTypeNormal, "PoolUpdated", fmt.Sprintf("Tenant pool %s updated", pool.Name))
		}

	}

	s.tenant = tenant
	if result, err := c.updatePools(ctx, s); result != nil {
		return WrapResult(*result, err)
	}
	tenant, restartPools := s.tenant, s.pools

	if restartsByOperator {
		requeue, err := c.syncRestarts(ctx, tenant, restartPools, tenantConfiguration, expanding)
		if errors.Is(err, errTenantChanged) {
			return WrapResult(Result{RequeueAfter: time.Second}, nil)
		}
		if err != nil {
			return WrapResult(Result{}, err)
		}
		if requeue > 0 {
			return WrapResult(Result{RequeueAfter: requeue}, nil)
		}
		if expanding {
			// every pod runs the configuration with the new pool
			if tenant, err = c.poolsInitialized(ctx, tenant); err != nil {
				return WrapResult(Result{}, err)
			}
		}
		if len(poolsRemoved) > 0 {
			// every remaining pod runs the configuration without them
			if tenant, err = c.removePools(ctx, tenant, poolsRemoved); err != nil {
				return WrapResult(Result{}, err)
			}
		}
	} else if tenant, err = c.clearRestartStatus(ctx, tenant); err != nil {
		return WrapResult(Result{}, err)
	}

	s.tenant = tenant
	return c.provision(ctx, s)
}

// enqueueTenant takes a Tenant resource and converts it into a namespace/name
// string which is then put onto the work queue. This method should *not* be
// passed resources of any type other than Tenant.
func (c *Controller) enqueueTenant(obj interface{}) {
	key, err := cache.MetaNamespaceKeyFunc(obj)
	if err != nil {
		runtime.HandleError(err)
		return
	}
	if !c.namespacesToWatch.IsEmpty() {
		meta, err := meta.Accessor(obj)
		if err != nil {
			runtime.HandleError(err)
			return
		}
		if !c.namespacesToWatch.Contains(meta.GetNamespace()) {
			klog.Infof("Ignoring tenant `%s` in namespace that is not watched by this controller.", key)
			return
		}
	}

	c.workqueue.AddRateLimited(key)
}

// handleObject will take any resource implementing metav1.Object and attempt
// to find the Tenant resource that 'owns' it. It does this by looking at the
// objects metadata.ownerReferences field for an appropriate OwnerReference.
// It then enqueues that Tenant resource to be processed. If the object does not
// have an appropriate OwnerReference, it will simply be skipped.
func (c *Controller) handleObject(obj interface{}) {
	var object metav1.Object
	var ok bool
	if object, ok = obj.(metav1.Object); !ok {
		tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			runtime.HandleError(fmt.Errorf("error decoding object, invalid type"))
			return
		}
		object, ok = tombstone.Obj.(metav1.Object)
		if !ok {
			runtime.HandleError(fmt.Errorf("error decoding object tombstone, invalid type"))
			return
		}
		klog.V(4).Infof("Recovered deleted object '%s' from tombstone", object.GetName())
	}
	klog.V(4).Infof("Processing object: %s", object.GetName())
	if ownerRef := metav1.GetControllerOf(object); ownerRef != nil {
		// If this object is not owned by a Tenant, we should not do anything more
		// with it.
		if ownerRef.Kind != "Tenant" {
			return
		}

		tenant, err := c.minioClientSet.MinioV2().Tenants(object.GetNamespace()).Get(context.Background(), ownerRef.Name, metav1.GetOptions{})
		if err != nil {
			klog.V(4).Infof("ignoring orphaned object '%s' of tenant '%s'", object.GetSelfLink(), ownerRef.Name)
			return
		}

		c.enqueueTenant(tenant)
		return
	}
}

func (c *Controller) handleSecret(obj interface{}, oldObj interface{}) {
	ns := miniov2.GetNSFromFile()
	var secret *corev1.Secret
	var ok bool
	if secret, ok = obj.(*corev1.Secret); !ok {
		runtime.HandleError(fmt.Errorf("error decoding object, invalid type"))
		return
	}
	// Observe secrets in the Operator namespace
	if secret.Namespace == ns {
		// a secret with prefix "operator-ca-tls" changed, reload all trusted CA certificates
		if strings.HasPrefix(secret.Name, OperatorCATLSSecretName) {
			klog.Infof("Secret '%s/%s' changed", secret.Namespace, secret.Name)
			var oldSecret *corev1.Secret
			if oldObj != nil {
				if oldCasted, ok := oldObj.(*corev1.Secret); ok {
					oldSecret = oldCasted
				}
			}
			// Add new certificates to Transport Certs if any changed
			if !c.TrustTLSCertificatesInSecretIfChanged(secret, oldSecret) {
				klog.Infof("No new certificate was added from secret '%s/%s'", secret.Name, secret.Name)
			}
		}
	}
}

// MinIOControllerRateLimiter is a no-arg constructor for a default rate limiter for a workqueue for our controller.
// both overall and per-item rate limiting.  The overall is a token bucket and the per-item is exponential
func MinIOControllerRateLimiter() queue.RateLimiter {
	return queue.NewMaxOfRateLimiter(
		queue.NewItemExponentialFailureRateLimiter(5*time.Second, 60*time.Second),
		// 10 qps, 100 bucket size.  This is only for retry speed and its only the overall factor (not per item)
		&queue.BucketRateLimiter{Limiter: rate.NewLimiter(rate.Limit(10), 100)},
	)
}

type patchAnnotation struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value string `json:"value"`
}

func processNextItem(workqueue queue.RateLimitingInterface, syncer func(key string) (Result, error)) bool {
	obj, shutdown := workqueue.Get()
	if shutdown {
		return false
	}

	// We wrap this block in a func so we can defer c.workqueue.Done.
	processItem := func(obj interface{}) error {
		// We call Done here so the workqueue knows we have finished
		// processing this item. We also must remember to call Forget if we
		// do not want this work item being re-queued. For example, we do
		// not call Forget if a transient error occurs, instead the item is
		// put back on the workqueue and attempted again after a back-off
		// period.
		defer workqueue.Done(obj)
		var key string
		var ok bool
		// We expect strings to come off the workqueue. These are of the
		// form namespace/name. We do this as the delayed nature of the
		// workqueue means the items in the informer cache may actually be
		// more up to date that when the item was initially put onto the
		// workqueue.
		if key, ok = obj.(string); !ok {
			// As the item in the workqueue is actually invalid, we call
			// Forget here else we'd go into a loop of attempting to
			// process a work item that is invalid.
			workqueue.Forget(obj)
			runtime.HandleError(fmt.Errorf("expected string in workqueue but got %#v", obj))
			return nil
		}
		klog.V(2).Infof("Key from workqueue: %s", key)

		result, err := syncer(key)
		switch {
		case err != nil:
			workqueue.AddRateLimited(key)
			return fmt.Errorf("error syncing '%s': %s", key, err.Error())
		case result.RequeueAfter > 0:
			// The result.RequeueAfter request will be lost, if it is returned
			// along with a non-nil error. But this is intended as
			// We need to drive to stable reconcile loops before queuing due
			// to result.RequestAfter
			workqueue.Forget(obj)
			workqueue.AddAfter(key, result.RequeueAfter)
		case result.Requeue:
			workqueue.AddRateLimited(key)
		default:
			// Finally, if no error occurs we Forget this item so it does not
			// get queued again until another change happens.
			workqueue.Forget(obj)
			klog.V(4).Infof("Successfully synced '%s'", key)
		}
		return nil
	}

	if err := processItem(obj); err != nil {
		runtime.HandleError(err)
		return true
	}
	return true
}
