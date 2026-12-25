// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package crd

import (
	"context"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	kedaClient "github.com/kedacore/keda/v2/pkg/generated/clientset/versioned"
	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	_ "k8s.io/client-go/plugin/pkg/client/auth"
	"k8s.io/client-go/rest"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/utils"
)

const (
	EnvKubeClientQps   = "KUBE_CLIENT_QPS"
	EnvKubeClientBurst = "KUBE_CLIENT_BURST"
)

type (
	ClientGeneratorInterface interface {
		GetRestConfig() (*rest.Config, error)
		GetFissionClient() (versioned.Interface, error)
		GetKubernetesClient() (kubernetes.Interface, error)
		GetApiExtensionsClient() (apiextensionsclient.Interface, error)
		GetMetricsClient() (metricsclient.Interface, error)
		GetKedaClient() (kedaClient.Interface, error)
		GetGatewayClient() (client.Client, error)
	}

	ClientGenerator struct {
		restConfig *rest.Config
	}
)

func (cg *ClientGenerator) getRestConfig() (*rest.Config, error) {
	if cg.restConfig != nil {
		return cg.restConfig, nil
	}

	var err error
	cg.restConfig, err = config.GetConfig()
	if err != nil {
		return nil, err
	}

	qps, _ := utils.GetUIntValueFromEnv(EnvKubeClientQps)
	burst, _ := utils.GetIntValueFromEnv(EnvKubeClientBurst)

	// Set QPS and Burst to higher values to avoid throttling
	if qps == 0 {
		qps = 200
	}
	if burst == 0 {
		burst = 500
	}
	cg.restConfig.QPS = float32(qps)
	cg.restConfig.Burst = burst

	return cg.restConfig, nil
}

func (cg *ClientGenerator) GetRestConfig() (*rest.Config, error) {
	return cg.getRestConfig()
}

func (cg *ClientGenerator) GetFissionClient() (versioned.Interface, error) {
	config, err := cg.getRestConfig()
	if err != nil {
		return nil, err
	}
	return versioned.NewForConfig(config)
}

func (cg *ClientGenerator) GetKubernetesClient() (kubernetes.Interface, error) {
	config, err := cg.getRestConfig()
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(config)
}

func (cg *ClientGenerator) GetApiExtensionsClient() (apiextensionsclient.Interface, error) {
	config, err := cg.getRestConfig()
	if err != nil {
		return nil, err
	}
	return apiextensionsclient.NewForConfig(config)
}

func (cg *ClientGenerator) GetMetricsClient() (metricsclient.Interface, error) {
	config, err := cg.getRestConfig()
	if err != nil {
		return nil, err
	}
	return metricsclient.NewForConfig(config)
}

func (cg *ClientGenerator) GetKedaClient() (kedaClient.Interface, error) {
	config, err := cg.getRestConfig()
	if err != nil {
		return nil, err
	}
	return kedaClient.NewForConfig(config)
}

func (cg *ClientGenerator) GetGatewayClient() (client.Client, error) {
	config, err := cg.getRestConfig()
	if err != nil {
		return nil, err
	}
	// Only HTTPRoutes are managed. Map the stable API directly so creating
	// this uncached client needs neither discovery nor an informer.
	scheme := runtime.NewScheme()
	if err := gwapiv1.Install(scheme); err != nil {
		return nil, err
	}
	gv := schema.GroupVersion{Group: gwapiv1.GroupName, Version: gwapiv1.GroupVersion.Version}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{gv})
	mapper.Add(gv.WithKind("HTTPRoute"), meta.RESTScopeNamespace)
	return client.New(config, client.Options{Scheme: scheme, Mapper: mapper})
}

func NewClientGenerator() *ClientGenerator {
	return &ClientGenerator{}
}

func NewClientGeneratorWithRestConfig(restConfig *rest.Config) *ClientGenerator {
	return &ClientGenerator{restConfig: restConfig}
}

// waitForCRD polls listFn until it succeeds or 30s elapses — the shared "is this
// CRD served and accessible yet?" gate. Each caller passes the List for the type
// it actually has RBAC for; logging stays with the caller so it can include
// type-specific fields (e.g. the namespace).
func waitForCRD(ctx context.Context, label string, listFn func(context.Context) error) error {
	start := time.Now()
	for {
		if err := listFn(ctx); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
		if time.Since(start) > 30*time.Second {
			return fmt.Errorf("timeout waiting for %s CRD access", label)
		}
	}
}

// WaitForFunctionCRDs does a timeout to check if CRDs have been installed
func WaitForFunctionCRDs(ctx context.Context, logger logr.Logger, fissionClient versioned.Interface) error {
	defaultNs := utils.DefaultNSResolver().DefaultNamespace
	if defaultNs == "" {
		defaultNs = metav1.NamespaceDefault
	}
	logger.Info("Checking function CRD access", "namespace", defaultNs, "timeout", "30s")
	return waitForCRD(ctx, "function", func(ctx context.Context) error {
		_, err := fissionClient.CoreV1().Functions(defaultNs).List(ctx, metav1.ListOptions{})
		return err
	})
}

// WaitForTenantCRDs gates on the cluster-scoped FissionTenant CRD being served
// and accessible. The tenant controller watches FissionTenants — not Functions —
// and its least-privilege RBAC deliberately grants no function access, so it must
// gate on the type it actually reconciles. Using WaitForFunctionCRDs here would
// 30s-timeout on a Forbidden list and crash the controller, so it would never
// provision tenant auth keys — wedging every fetcher pod in CreateContainerConfigError.
func WaitForTenantCRDs(ctx context.Context, logger logr.Logger, fissionClient versioned.Interface) error {
	logger.Info("Checking FissionTenant CRD access", "timeout", "30s")
	return waitForCRD(ctx, "FissionTenant", func(ctx context.Context) error {
		_, err := fissionClient.CoreV1().FissionTenants().List(ctx, metav1.ListOptions{})
		return err
	})
}
