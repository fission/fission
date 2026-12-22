// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package kubewatcher

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"

	"github.com/go-logr/logr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/publisher"
	"github.com/fission/fission/pkg/utils"
)

type (
	KubeWatcher struct {
		ctx              context.Context
		mu               sync.Mutex // serializes registration with resolver cleanup
		isTenant         func(string) bool
		logger           logr.Logger
		watches          map[types.NamespacedName]*watchSubscription
		kubernetesClient kubernetes.Interface
		publisher        publisher.Publisher
	}

	watchSubscription struct {
		logger              logr.Logger
		watch               fv1.KubernetesWatchTrigger
		cancel              context.CancelFunc
		lastResourceVersion string
		kubernetesClient    kubernetes.Interface
		publisher           publisher.Publisher
	}
)

func MakeKubeWatcher(ctx context.Context, logger logr.Logger, kubernetesClient kubernetes.Interface, publisher publisher.Publisher) *KubeWatcher {
	kw := &KubeWatcher{ctx: ctx,
		logger:           logger.WithName("kube_watcher"),
		watches:          make(map[types.NamespacedName]*watchSubscription),
		kubernetesClient: kubernetesClient,
		publisher:        publisher,
	}
	return kw
}

// TODO lifted from kubernetes/pkg/kubectl/resource_printer.go.
//
// Stays on encoding/json (v1): the output is the payload delivered verbatim to
// user functions, and typed k8s objects are full of nil slices/maps that v1
// emits as null. json/v2 would emit [] / {} instead — a silent, user-visible
// payload change across every KubernetesWatchTrigger.
func printKubernetesObject(obj runtime.Object, w io.Writer) error {
	switch obj := obj.(type) {
	case *runtime.Unknown:
		var buf bytes.Buffer
		err := json.Indent(&buf, obj.Raw, "", "    ")
		if err != nil {
			return err
		}
		buf.WriteRune('\n')
		_, err = buf.WriteTo(w)
		return err
	}

	data, err := json.MarshalIndent(obj, "", "    ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

func createKubernetesWatch(ctx context.Context, kubeClient kubernetes.Interface, w *fv1.KubernetesWatchTrigger, resourceVersion string) (watch.Interface, error) {
	var wi watch.Interface
	var err error
	var watchTimeoutSec int64 = 120

	// Refuse cross-namespace targets — the webhook should already reject
	// these at admission, but reconcile loops can see stale objects on
	// upgraded clusters or on webhook-failurePolicy=Ignore deployments
	// (GHSA-gc3j-79f2-7vvw).
	if w.Spec.Namespace != "" && w.Spec.Namespace != w.Namespace {
		return nil, fmt.Errorf("cross-namespace watch is not allowed: trigger.namespace=%s spec.namespace=%s",
			w.Namespace, w.Spec.Namespace)
	}

	// An empty Spec.Namespace previously meant "watch all namespaces" via
	// client-go's empty-namespace semantics — a separate cross-tenant leak.
	// Coerce it to the trigger's own namespace so an unset field can never
	// resolve to cluster-wide visibility.
	target := w.Spec.Namespace
	if target == "" {
		target = w.Namespace
	}

	// Apply the same selector on the initial request and each reconnect.
	selector, err := labels.ValidatedSelectorFromSet(w.Spec.LabelSelector)
	if err != nil {
		return nil, fmt.Errorf("invalid watch label selector: %w", err)
	}
	listOptions := metav1.ListOptions{
		LabelSelector:   selector.String(),
		ResourceVersion: resourceVersion,
		TimeoutSeconds:  &watchTimeoutSec,
	}

	// TODO handle the full list of types
	switch strings.ToUpper(w.Spec.Type) {
	case "POD":
		wi, err = kubeClient.CoreV1().Pods(target).Watch(ctx, listOptions)
	case "SERVICE":
		wi, err = kubeClient.CoreV1().Services(target).Watch(ctx, listOptions)
	case "REPLICATIONCONTROLLER":
		wi, err = kubeClient.CoreV1().ReplicationControllers(target).Watch(ctx, listOptions)
	case "JOB":
		wi, err = kubeClient.BatchV1().Jobs(target).Watch(ctx, listOptions)
	default:
		err = errors.NewBadRequest(fmt.Sprintf("Error: unknown obj type '%v'", w.Spec.Type))
	}
	return wi, err
}

// Reserve the slot before opening the stream. A resolver refresh can
// cancel even an in-flight open without waiting for the API server.
func (kw *KubeWatcher) addWatch(w *fv1.KubernetesWatchTrigger) (bool, error) {
	key := types.NamespacedName{Namespace: w.Namespace, Name: w.Name}
	kw.mu.Lock()
	kw.removeLocked(key)
	if !kw.active(w.Namespace) {
		kw.mu.Unlock()
		return false, nil
	}
	ctx, ws := newSubscription(kw.ctx, kw.logger, w, kw.kubernetesClient, kw.publisher)
	kw.watches[key] = ws
	kw.mu.Unlock()

	err := ws.start(ctx)
	kw.mu.Lock()
	defer kw.mu.Unlock()
	if kw.watches[key] != ws {
		return false, nil
	}
	if err != nil || !kw.active(w.Namespace) {
		kw.removeLocked(key)
		return false, err
	}
	return true, nil
}

func (kw *KubeWatcher) active(namespace string) bool {
	return kw.isTenant == nil || kw.isTenant(namespace)
}

func (kw *KubeWatcher) removeWatch(key types.NamespacedName) {
	kw.mu.Lock()
	defer kw.mu.Unlock()
	kw.removeLocked(key)
}

func (kw *KubeWatcher) removeLocked(key types.NamespacedName) {
	if ws := kw.watches[key]; ws != nil {
		ws.stop()
		delete(kw.watches, key)
	}
}

// The tenant predicate filters subsequent delete events for removed tenants.
func (kw *KubeWatcher) pruneInactive() bool {
	kw.mu.Lock()
	defer kw.mu.Unlock()
	for key := range kw.watches {
		if !kw.active(key.Namespace) {
			kw.removeLocked(key)
		}
	}
	return false
}

func newSubscription(parent context.Context, logger logr.Logger, w *fv1.KubernetesWatchTrigger, kubeClient kubernetes.Interface, p publisher.Publisher) (context.Context, *watchSubscription) {
	ctx, cancel := context.WithCancel(parent)
	return ctx, &watchSubscription{cancel: cancel, logger: logger.WithName("watch_subscription"), watch: *w, kubernetesClient: kubeClient, publisher: p}
}

func MakeWatchSubscription(ctx context.Context, logger logr.Logger, w *fv1.KubernetesWatchTrigger, kubeClient kubernetes.Interface, p publisher.Publisher) (*watchSubscription, error) {
	ctx, ws := newSubscription(ctx, logger, w, kubeClient, p)
	if err := ws.start(ctx); err != nil {
		ws.stop()
		return nil, err
	}
	return ws, nil
}

// The controller workqueue backs off on initial failures.
func (ws *watchSubscription) start(ctx context.Context) error {
	stream, err := createKubernetesWatch(ctx, ws.kubernetesClient, &ws.watch, "")
	if err != nil {
		return err
	}
	go ws.eventDispatchLoop(ctx, stream)
	return nil
}

func (ws *watchSubscription) stop() { ws.cancel() }

func getResourceVersion(obj runtime.Object) (string, error) {
	m, err := meta.Accessor(obj)
	if err != nil {
		return "", err
	}
	return m.GetResourceVersion(), nil
}

// Only this goroutine owns stream handles. Cancellation can race a
// successful Watch call, including one that ignores context cancellation.
func (ws *watchSubscription) eventDispatchLoop(ctx context.Context, stream watch.Interface) {
	defer ws.stop()
	for {
		delay := ws.consume(ctx, stream)
		stream.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			if delay > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
			}
			var err error
			stream, err = createKubernetesWatch(ctx, ws.kubernetesClient, &ws.watch, ws.lastResourceVersion)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return
			}
			ws.logger.Error(err, "failed to reopen watch", "watch_name", ws.watch.Name)
			if errors.IsResourceExpired(err) || errors.IsGone(err) {
				ws.lastResourceVersion = ""
			}
			delay = min(30*time.Second, max(500*time.Millisecond, delay*2))
		}
	}
}

// A normal timeout resumes at the last resource version. A watch error
// delays the next attempt and an expired cursor requires a fresh watch.
func (ws *watchSubscription) consume(ctx context.Context, stream watch.Interface) time.Duration {
	for ctx.Err() == nil {
		var ev watch.Event
		var more bool
		select {
		case <-ctx.Done():
			return 0
		case ev, more = <-stream.ResultChan():
			if !more {
				return 0
			}
		}
		if ev.Type == watch.Error {
			e := errors.FromObject(ev.Object)
			ws.logger.Error(e, "watch error", "watch_name", ws.watch.Name)
			if errors.IsResourceExpired(e) || errors.IsGone(e) {
				ws.lastResourceVersion = ""
			}
			return time.Second
		}
		rv, err := getResourceVersion(ev.Object)
		if err != nil {
			ws.logger.Error(err, "error getting resourceVersion from object", "watch_name", ws.watch.Name)
		} else {
			ws.lastResourceVersion = rv
		}

		// Serialize the object
		var buf bytes.Buffer
		err = printKubernetesObject(ev.Object, &buf)
		if err != nil {
			ws.logger.Error(err, "failed to serialize object", "watch_name", ws.watch.Name)
			// TODO send a POST request indicating error
		}

		// Event and object type aren't in the serialized object
		headers := map[string]string{
			"Content-Type":             "application/json",
			"X-Kubernetes-Event-Type":  string(ev.Type),
			"X-Kubernetes-Object-Type": reflect.TypeOf(ev.Object).Elem().Name(),
		}

		// TODO support other function ref types. Or perhaps delegate to router?
		if ws.watch.Spec.FunctionReference.Type != fv1.FunctionReferenceTypeFunctionName {
			ws.logger.Error(nil, "unsupported function ref type - cannot publish event", "type", ws.watch.Spec.FunctionReference.Type,
				"watch_name", ws.watch.Name)
			continue
		}

		// with the addition of multi-tenancy, the users can create functions in any namespace. however,
		// the triggers can only be created in the same namespace as the function.
		// so essentially, function namespace = trigger namespace.
		// RFC-0025: append the alias/version suffix when the reference carries
		// one; resolution stays entirely router-side.
		url := utils.UrlForFunctionReference(ws.watch.Spec.FunctionReference, ws.watch.Namespace)
		ws.publisher.Publish(ctx, buf.String(), headers, http.MethodPost, url)
	}
	return 0
}
