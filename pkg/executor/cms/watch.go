// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package cms

import (
	"context"
	"sync"

	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	fcontroller "github.com/fission/fission/pkg/controller"
)

// A watch registered after election sees a changed object as
// an initial Add and loses the rotation. Subscribe before the cache starts.
// The controller still owns its queue and only the leader runs workers.
func registerWatch(ctx context.Context, mgr ctrl.Manager, obj client.Object, w *configWatch, r reconcile.Reconciler, name string) error {
	informer, err := mgr.GetCache().GetInformer(ctx, obj)
	if err != nil {
		return err
	}
	if _, err := informer.AddEventHandler(w); err != nil {
		return err
	}
	c, err := controller.New(fcontroller.Name(mgr, name), mgr, controller.Options{Reconciler: r})
	if err != nil {
		return err
	}
	return c.Watch(w)
}

// Keep just the changed keys during election. Reconciliation always reads
// the current object, so repeated updates need only one queue entry.
type configWatch struct {
	mu      sync.Mutex
	pending map[ctrl.Request]struct{}
	enqueue func(ctrl.Request)
}

func newConfigWatch() *configWatch {
	return &configWatch{pending: make(map[ctrl.Request]struct{})}
}

// Start switches event delivery under the same lock used by OnUpdate.
func (w *configWatch) Start(_ context.Context, q workqueue.TypedRateLimitingInterface[ctrl.Request]) error {
	w.mu.Lock()
	pending := w.pending
	w.pending = nil
	w.enqueue = q.Add
	w.mu.Unlock()
	for key := range pending {
		q.Add(key)
	}
	return nil
}

// Skip startup replay. A later Add can replace a deleted object or supply
// a previously missing optional reference to an existing Function.
func (w *configWatch) OnAdd(added any, initial bool) {
	if obj, ok := added.(client.Object); ok && !initial {
		w.changed(obj)
	}
}

func (w *configWatch) OnUpdate(previous, current any) {
	old, ok := previous.(client.Object)
	if !ok {
		return
	}
	obj, ok := current.(client.Object)
	if !ok || old.GetResourceVersion() == obj.GetResourceVersion() {
		return
	}
	w.changed(obj)
}

func (w *configWatch) changed(obj client.Object) {
	key := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(obj)}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.enqueue == nil {
		w.pending[key] = struct{}{}
		return
	}
	w.enqueue(key)
}

// Bound standby memory to keys that still exist.
func (w *configWatch) OnDelete(deleted any) {
	if tombstone, ok := deleted.(cache.DeletedFinalStateUnknown); ok {
		deleted = tombstone.Obj
	}
	if obj, ok := deleted.(client.Object); ok {
		w.mu.Lock()
		delete(w.pending, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(obj)})
		w.mu.Unlock()
	}
}
