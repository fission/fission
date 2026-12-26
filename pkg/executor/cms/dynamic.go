// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package cms

import (
	"context"
	"sync"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/metadata/metadatainformer"
	"k8s.io/client-go/tools/cache"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/fission/fission/pkg/utils"
)

var (
	mapsResource    = corev1.SchemeGroupVersion.WithResource("configmaps")
	secretsResource = corev1.SchemeGroupVersion.WithResource("secrets")
)

// Runtime namespaces are absent from the manager's static cache. Watch only
// metadata and feed the same leader queues used for the seeded namespaces.
type tenantWatches struct {
	logger   logr.Logger
	resolver *utils.NamespaceResolver
	seeded   map[string]string
	client   metadata.Interface
	queues   map[schema.GroupVersionResource]*configWatch

	mu     sync.Mutex
	leader context.Context
	active map[string]*namespaceWatch
}

type namespaceWatch struct {
	cancel  context.CancelFunc
	factory metadatainformer.SharedInformerFactory
	stores  map[schema.GroupVersionResource]cache.Store
}

func (w *tenantWatches) NeedLeaderElection() bool { return true }

func (w *tenantWatches) Start(ctx context.Context) error {
	w.mu.Lock()
	w.leader = ctx
	w.active = make(map[string]*namespaceWatch)
	w.mu.Unlock()
	w.syncTenants()
	<-ctx.Done()
	w.syncTenants()
	return nil
}

// syncTenants runs after a successful resolver refresh. The manager can
// start the resolver before this runnable. Start also reads the live set.
func (w *tenantWatches) syncTenants() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.leader == nil {
		return false
	}
	wanted := w.resolver.FissionResourceNamespaces()
	for ns, watch := range w.active {
		if _, ok := wanted[ns]; !ok || w.leader.Err() != nil {
			watch.cancel()
			watch.factory.Shutdown()
			delete(w.active, ns)
		}
	}
	if w.leader.Err() != nil {
		return false
	}
	pending := false
	for ns := range wanted {
		if _, ok := w.seeded[ns]; ok || ns == "" || w.active[ns] != nil {
			continue
		}
		if err := w.startNamespace(ns); err != nil {
			w.logger.Error(err, "starting configuration watches", "namespace", ns)
			pending = true
		}
	}
	return pending
}

func (w *tenantWatches) startNamespace(ns string) error {
	factory := metadatainformer.NewFilteredSharedInformerFactory(w.client, 0, ns, nil)
	stores := make(map[schema.GroupVersionResource]cache.Store)
	for resource, queue := range w.queues {
		inf := factory.ForResource(resource).Informer()
		// Drop annotations too. Last-applied configuration may contain data.
		if err := inf.SetTransform(func(obj any) (any, error) {
			m, err := meta.Accessor(obj)
			if err != nil {
				return nil, err
			}
			return &metav1.PartialObjectMetadata{ObjectMeta: configMetadata(m)}, nil
		}); err != nil {
			return err
		}
		if _, err := inf.AddEventHandler(queue); err != nil {
			return err
		}
		stores[resource] = inf.GetStore()
	}
	ctx, cancel := context.WithCancel(w.leader)
	w.active[ns] = &namespaceWatch{cancel: cancel, factory: factory, stores: stores}
	factory.StartWithContext(ctx)
	return nil
}

// A queued key may outlive its tenant. Only read a still-active store.
// Never fall through to a wider API read for a missing runtime namespace.
func (w *tenantWatches) lookup(req ctrl.Request, resource schema.GroupVersionResource) (*metav1.ObjectMeta, bool, error) {
	if w == nil {
		return nil, false, nil
	}
	if _, ok := w.seeded[req.Namespace]; ok {
		return nil, false, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	watch := w.active[req.Namespace]
	if watch == nil || w.leader.Err() != nil || !w.resolver.IsTenant(req.Namespace) {
		return nil, true, nil
	}
	obj, ok, err := watch.stores[resource].GetByKey(req.Namespace + "/" + req.Name)
	if err != nil || !ok {
		return nil, true, err
	}
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil, true, err
	}
	out := configMetadata(m)
	return &out, true, nil
}

func configMetadata(m metav1.Object) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Namespace:       m.GetNamespace(),
		Name:            m.GetName(),
		UID:             m.GetUID(),
		ResourceVersion: m.GetResourceVersion(),
	}
}
