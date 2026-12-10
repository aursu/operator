// Copyright (C) 2020 MinIO, Inc.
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
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	stsv1alpha1 "github.com/minio/operator/pkg/apis/sts.min.io/v1alpha1"

	"github.com/minio/pkg/env"

	"github.com/minio/operator/pkg"
	"github.com/minio/operator/pkg/resources/statefulsets"

	"k8s.io/client-go/tools/clientcmd"

	"github.com/minio/minio-go/v7/pkg/set"
	"k8s.io/client-go/rest"

	"k8s.io/klog/v2"

	v2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	stsv1beta1 "github.com/minio/operator/pkg/apis/sts.min.io/v1beta1"
	clientset "github.com/minio/operator/pkg/client/clientset/versioned"
	informers "github.com/minio/operator/pkg/client/informers/externalversions"
	promclientset "github.com/prometheus-operator/prometheus-operator/pkg/client/versioned"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubeinformers "k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/metadata/metadatainformer"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// OperatorWatchedNamespaceEnv Env variable name, the namespaces which the operator watches for MinIO tenants. Defaults to "" for all namespaces.
	OperatorWatchedNamespaceEnv = "WATCHED_NAMESPACE"
	// HostnameEnv Host name env variable
	HostnameEnv = "HOSTNAME"
)

var (
	masterURL     string
	kubeconfig    string
	hostsTemplate string
	checkVersion  bool

	onlyOneSignalHandler = make(chan struct{})
	shutdownSignals      = []os.Signal{os.Interrupt, syscall.SIGTERM}
)

func init() {
	klog.InitFlags(nil)
	klog.LogToStderr(true)
	flag.StringVar(&kubeconfig, "kubeconfig", "", "path to a kubeconfig. Only required if out-of-cluster")
	flag.StringVar(&masterURL, "master", "", "the address of the Kubernetes API server. Overrides any value in kubeconfig. Only required if out-of-cluster")
	flag.StringVar(&hostsTemplate, "hosts-template", "", "the go template to use for hostname formatting of name fields (StatefulSet, CIService, HLService, Ellipsis, Domain)")
	flag.BoolVar(&checkVersion, "version", false, "print version")
}

// StartOperator starts the MinIO Operator controller
func StartOperator(kubeconfig string) {
	_ = v2.AddToScheme(scheme.Scheme)
	_ = stsv1beta1.AddToScheme(scheme.Scheme)
	_ = stsv1alpha1.AddToScheme(scheme.Scheme)
	klog.Info("Starting MinIO Operator")

	// set up signals, so we handle the first shutdown signal gracefully
	ctx, cancel := setupSignalHandler(context.Background())
	defer cancel()

	flag.Parse()

	if checkVersion {
		fmt.Println(pkg.Version)
		return
	}

	// Before anything else: without a sidecar image no tenant pod can be built.
	sidecarImage, sidecarSource, err := statefulsets.SidecarImage()
	if err != nil {
		klog.Fatalf("Sidecar image: %v", err)
	}
	klog.Infof("Sidecar image for tenant pods: %s (from %s)", sidecarImage, sidecarSource)

	var cfg *rest.Config

	if token := env.Get("DEV_MODE", ""); token == "on" {
		klog.Info("DEV_MODE present, running dev mode")
		cfg = &rest.Config{
			Host:            "http://localhost:8001",
			TLSClientConfig: rest.TLSClientConfig{Insecure: true},
			APIPath:         "/",
			BearerToken:     "",
		}
	} else {
		// Look for incluster config by default
		cfg, err = rest.InClusterConfig()
	}
	// If config is passed as a flag use that instead
	if kubeconfig != "" {
		cfg, err = clientcmd.BuildConfigFromFlags(masterURL, kubeconfig)
	}
	if err != nil {
		klog.Fatalf("Error building kubeconfig: %s", err.Error())
	}

	k8sClient, err := client.New(cfg, client.Options{})
	if err != nil {
		klog.Fatalf("Error building k8sClient: %s", err.Error())
	}

	kubeClient, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		klog.Fatalf("Error building Kubernetes clientset: %s", err.Error())
	}

	controllerClient, err := clientset.NewForConfig(cfg)
	if err != nil {
		klog.Fatalf("Error building MinIO clientset: %s", err.Error())
	}

	promClient, err := promclientset.NewForConfig(cfg)
	if err != nil {
		klog.Errorf("Error building Prometheus clientset: %v", err.Error())
	}

	// Get a comma separated list of namespaces to watch
	namespacesENv, isNamespaced := os.LookupEnv(OperatorWatchedNamespaceEnv)
	var namespaces set.StringSet
	if isNamespaced {
		namespaces = set.NewStringSet()
		rawNamespaces := strings.Split(namespacesENv, ",")
		for _, nsStr := range rawNamespaces {
			if nsStr != "" {
				namespaces.Add(strings.TrimSpace(nsStr))
			}
		}
		klog.Infof("Watching only namespaces: %s", strings.Join(namespaces.ToSlice(), ","))
	}

	kubeInformerFactoryInOperatorNamespace := kubeinformers.NewSharedInformerFactoryWithOptions(kubeClient, time.Hour*1, kubeinformers.WithNamespace(v2.GetNSFromFile()))
	kubeInformerFactory := kubeinformers.NewSharedInformerFactory(kubeClient, time.Second*30)
	minioInformerFactory := informers.NewSharedInformerFactory(controllerClient, time.Second*30)
	podName := os.Getenv(HostnameEnv)
	if podName == "" {
		klog.Infof("Could not determine %s, defaulting to pod name: operator-pod", HostnameEnv)
		podName = "operator-pod"
	}

	// Metadata only: the Operator learns that a tenant's Secret changed, not
	// what it holds; it reads the Secrets it renders from when it syncs the
	// tenant (fork note 27).
	metadataClient, err := metadata.NewForConfig(cfg)
	if err != nil {
		klog.Fatalf("Error building metadata client: %s", err.Error())
	}
	metadataInformerFactory := metadatainformer.NewSharedInformerFactory(metadataClient, time.Hour*1)
	tenantSecretInformer := metadataInformerFactory.ForResource(corev1.SchemeGroupVersion.WithResource("secrets")).Informer()

	// The ControllerRevisions of the tenants' pool StatefulSets (they carry
	// the tenant label of the pod template), cached instead of listed from
	// the API in every sync (fork note 45).
	revisionInformerFactory := kubeinformers.NewSharedInformerFactoryWithOptions(kubeClient, time.Hour*1,
		kubeinformers.WithTweakListOptions(func(options *metav1.ListOptions) { options.LabelSelector = v2.TenantLabel }))
	revisionInformer := revisionInformerFactory.Apps().V1().ControllerRevisions()

	mainController := NewController(
		podName,
		namespaces,
		kubeClient,
		k8sClient,
		controllerClient,
		promClient,
		hostsTemplate,
		pkg.Version,
		kubeInformerFactory,
		minioInformerFactory.Minio().V2().Tenants(),
		minioInformerFactory.Sts().V1beta1().PolicyBindings(),
		kubeInformerFactoryInOperatorNamespace,
		tenantSecretInformer,
		revisionInformer,
	)

	go kubeInformerFactory.Start(ctx.Done())
	go minioInformerFactory.Start(ctx.Done())
	go kubeInformerFactoryInOperatorNamespace.Start(ctx.Done())
	go metadataInformerFactory.Start(ctx.Done())
	go revisionInformerFactory.Start(ctx.Done())

	if err = mainController.Start(ctx, cancel, 2); err != nil {
		klog.Fatalf("Error running mainController: %s", err.Error())
	}

	<-ctx.Done()
	klog.Info("Shutting down the MinIO Operator")
	mainController.Stop()
}

// setupSignalHandler registered for SIGTERM and SIGINT. A stop channel is returned
// which is closed on one of these signals. If a second signal is caught, the program
// is terminated with exit code 1.
func setupSignalHandler(ctx context.Context) (context.Context, context.CancelFunc) {
	// panics when called twice
	close(onlyOneSignalHandler)

	return signal.NotifyContext(ctx, shutdownSignals...)
}

// Result contains the result of a sync invocation.
type Result struct {
	// Requeue tells the Controller to requeue the reconcile key.  Defaults to false.
	Requeue bool

	// RequeueAfter if greater than 0, tells the Controller to requeue the reconcile key after the Duration.
	// Implies that Requeue is true, there is no need to set Requeue to true at the same time as RequeueAfter.
	RequeueAfter time.Duration
}

// WrapResult is wrap for result.
// We can find where return result.
func WrapResult(result Result, err error) (Result, error) {
	return result, err
}
