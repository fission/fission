// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"

	"github.com/go-logr/logr"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/crd"
	"github.com/fission/fission/pkg/router/util"
)

// Environment variables that configure the gateway route provider. They are
// set by the Helm chart from the gatewayAPI.* values.
const (
	// envGatewayAPIEnabled gates registration of the gateway route provider.
	envGatewayAPIEnabled = "GATEWAY_API_ENABLED"
	// envGatewayDefaultParentRef is an optional default Gateway parentRef used
	// for triggers that request the gateway provider without listing their own.
	// Format: "name" or "namespace/name".
	envGatewayDefaultParentRef = "GATEWAY_DEFAULT_PARENTREF"
)

// buildRouteProviders assembles the route providers the router runs. The
// ingress provider is always present (it serves the deprecated CreateIngress
// path and RouteConfig.Provider == "ingress"); the gateway provider is added
// only when GATEWAY_API_ENABLED is set, so the gateway.networking.k8s.io RBAC
// is required only when an operator opts in.
func buildRouteProviders(logger logr.Logger, kubeClient kubernetes.Interface, restConfig *rest.Config, cache client.Reader) ([]RouteProvider, error) {
	ingress := newIngressRouteProvider(logger, kubeClient)
	ingress.cache = cache
	providers := []RouteProvider{ingress}

	if enabled, _ := strconv.ParseBool(os.Getenv(envGatewayAPIEnabled)); enabled {
		gwClient, err := crd.NewClientGeneratorWithRestConfig(restConfig).GetGatewayClient()
		if err != nil {
			return nil, fmt.Errorf("building gateway api client: %w", err)
		}
		defaultRefs, err := parseDefaultParentRefs(os.Getenv(envGatewayDefaultParentRef))
		if err != nil {
			return nil, err
		}
		providers = append(providers, newGatewayRouteProvider(logger, gwClient, defaultRefs))
		logger.Info("gateway api route provider enabled", "defaultParentRefs", len(defaultRefs))
	}

	return providers, nil
}

// parseDefaultParentRefs parses the GATEWAY_DEFAULT_PARENTREF env value into a
// single default parentRef. An empty value yields no default (triggers must
// then specify their own parentRefs). The value is "name" or "namespace/name".
func parseDefaultParentRefs(raw string) ([]gwapiv1.ParentReference, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	ref := gwapiv1.ParentReference{}
	if ns, name, ok := strings.Cut(raw, "/"); ok {
		if ns == "" || name == "" {
			return nil, fmt.Errorf("invalid %s %q: expected \"name\" or \"namespace/name\"", envGatewayDefaultParentRef, raw)
		}
		ref.Namespace = new(gwapiv1.Namespace(ns))
		ref.Name = gwapiv1.ObjectName(name)
	} else {
		ref.Name = gwapiv1.ObjectName(raw)
	}
	return []gwapiv1.ParentReference{ref}, nil
}

// gatewayRouteProvider exposes HTTPTriggers through Gateway API HTTPRoute
// objects attached to an operator-managed Gateway (attach mode). HTTPRoutes
// live in podNamespace (the router's namespace) and are named after the
// trigger.
type gatewayRouteProvider struct {
	logger            logr.Logger
	client            client.Client
	namespace         string
	defaultParentRefs []gwapiv1.ParentReference
}

func newGatewayRouteProvider(logger logr.Logger, client client.Client, defaultParentRefs []gwapiv1.ParentReference) *gatewayRouteProvider {
	return &gatewayRouteProvider{
		logger:            logger.WithName("gateway_provider"),
		client:            client,
		namespace:         podNamespace,
		defaultParentRefs: defaultParentRefs,
	}
}

func (p *gatewayRouteProvider) Name() string { return string(fv1.RouteProviderGateway) }

// Reconcile brings the HTTPRoute for a trigger to its desired state
// (level-based): create it when the trigger requests the gateway provider and
// it is missing, update it when its spec/annotations drift, and delete it when
// the trigger requests a different provider or no external route.
func (p *gatewayRouteProvider) Reconcile(ctx context.Context, trigger *fv1.HTTPTrigger) error {
	if desiredRouteProvider(trigger) != fv1.RouteProviderGateway {
		return p.DeleteForTrigger(ctx, client.ObjectKeyFromObject(trigger))
	}

	desired := util.GetHTTPRouteSpec(p.namespace, trigger, p.defaultParentRefs)
	if len(desired.Spec.ParentRefs) == 0 {
		return fmt.Errorf("trigger %q requests the gateway provider but no parentRefs are set and the router has no default Gateway configured", trigger.Name)
	}

	existing := &gwapiv1.HTTPRoute{}
	err := p.client.Get(ctx, client.ObjectKeyFromObject(desired), existing)
	if k8serrors.IsNotFound(err) {
		err := p.client.Create(ctx, desired)
		if err != nil {
			return err
		}
		p.logger.V(1).Info("created httproute successfully for trigger", "trigger", trigger.Name)
		return nil
	}
	if err != nil {
		return err
	}

	if !ownsRoute(existing, client.ObjectKeyFromObject(trigger)) {
		return fmt.Errorf("HTTPRoute %s/%s does not belong to HTTPTrigger %s/%s", p.namespace, trigger.Name, trigger.Namespace, trigger.Name)
	}

	changes := false
	if !reflect.DeepEqual(existing.Annotations, desired.Annotations) {
		existing.Annotations = desired.Annotations
		changes = true
	}
	if !reflect.DeepEqual(existing.Spec, desired.Spec) {
		existing.Spec = desired.Spec
		changes = true
	}
	if changes {
		if err := p.client.Update(ctx, existing); err != nil {
			return err
		}
		p.logger.V(1).Info("updated httproute successfully for trigger", "trigger", trigger.Name)
	}
	return nil
}

func (p *gatewayRouteProvider) DeleteForTrigger(ctx context.Context, key types.NamespacedName) error {
	obj := &gwapiv1.HTTPRoute{}
	if err := p.client.Get(ctx, client.ObjectKey{Namespace: p.namespace, Name: key.Name}, obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !ownsRoute(obj, key) {
		return nil
	}
	return client.IgnoreNotFound(p.client.Delete(ctx, obj, client.Preconditions{UID: &obj.UID, ResourceVersion: &obj.ResourceVersion}))
}
