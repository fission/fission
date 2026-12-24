// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mqtrigger

import (
	"errors"
	"testing"

	kedafake "github.com/kedacore/keda/v2/pkg/generated/clientset/versioned/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

// mqtForKind builds a minimal-but-valid MessageQueueTrigger of the given kind.
// It carries no Secret so reconcileKedaObjects exercises the create path without an
// AuthenticationTrigger, keeping the keda fake interaction to ScaledObject only.
func mqtForKind(name, kind string) *fv1.MessageQueueTrigger {
	pollingInterval := int32(30)
	cooldownPeriod := int32(300)
	minReplicaCount := int32(0)
	maxReplicaCount := int32(100)
	return &fv1.MessageQueueTrigger{
		Name:      name,
		Namespace: metav1.NamespaceDefault,
		UID:       types.UID(name + "-uid"),
		Spec: fv1.MessageQueueTriggerSpec{
			FunctionReference: fv1.FunctionReference{
				Type: fv1.FunctionReferenceTypeFunctionName,
				Name: "test-func",
			},
			MessageQueueType: fv1.MessageQueueTypeKafka,
			Topic:            "topic",
			PollingInterval:  &pollingInterval,
			CooldownPeriod:   &cooldownPeriod,
			MinReplicaCount:  &minReplicaCount,
			MaxReplicaCount:  &maxReplicaCount,
			MqtKind:          kind,
		},
	}
}

// newTestScalerReconciler wires a scalerReconciler over fake clients: the cache
// client is seeded with objs, and the keda/kube side effects land in returnable
// fakes so the test can assert on the resulting KEDA objects.
func newTestScalerReconciler(t *testing.T, objs ...client.Object) (*scalerReconciler, *kedafake.Clientset) {
	t.Helper()
	kedaClient := kedafake.NewSimpleClientset()
	r := newScalerReconciler(
		loggerfactory.GetLogger(),
		crfake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(objs...).Build(),
		kedaClient,
		k8sfake.NewClientset(),
		"http://router.fission",
	)
	return r, kedaClient
}

func TestScalerReconciler(t *testing.T) {
	key := types.NamespacedName{Name: "mqt", Namespace: metav1.NamespaceDefault}
	req := ctrl.Request{NamespacedName: key}

	getScaledObject := func(t *testing.T, kc *kedafake.Clientset) (bool, error) {
		t.Helper()
		_, err := kc.KedaV1alpha1().ScaledObjects(metav1.NamespaceDefault).Get(t.Context(), "mqt", metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return err == nil, err
	}

	t.Run("first sight of a keda trigger creates the scaled object and caches it", func(t *testing.T) {
		t.Parallel()
		r, kc := newTestScalerReconciler(t, mqtForKind("mqt", MqtKindKeda))

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)

		exists, err := getScaledObject(t, kc)
		require.NoError(t, err)
		assert.True(t, exists, "keda trigger should create a ScaledObject")
		assert.NotNil(t, r.getLastSeen(key), "last-seen should be cached after a successful create")
	})

	t.Run("non-keda trigger is skipped, no keda objects created", func(t *testing.T) {
		t.Parallel()
		r, kc := newTestScalerReconciler(t, mqtForKind("mqt", MqtKindFission))

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)

		exists, err := getScaledObject(t, kc)
		require.NoError(t, err)
		assert.False(t, exists, "fission-kind trigger must not create a ScaledObject")
		assert.NotNil(t, r.getLastSeen(key), "last-seen is cached even for skipped fission triggers")
	})

	t.Run("unchanged keda trigger on re-reconcile is a no-op", func(t *testing.T) {
		t.Parallel()
		mqt := mqtForKind("mqt", MqtKindKeda)
		r, kc := newTestScalerReconciler(t, mqt)

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)
		// An identical spec should leave the resources untouched.
		kc.ClearActions()
		_, err = r.Reconcile(t.Context(), req)
		require.NoError(t, err)

		for _, a := range kc.Actions() {
			assert.Equal(t, "get", a.GetVerb())
		}
		exists, err := getScaledObject(t, kc)
		require.NoError(t, err)
		assert.True(t, exists)
		assert.NotNil(t, r.getLastSeen(key))
	})

	t.Run("deleted trigger forgets its last-seen entry", func(t *testing.T) {
		t.Parallel()
		// Empty cache client: Get returns NotFound (the MQT is gone).
		r, _ := newTestScalerReconciler(t)
		r.setLastSeen(key, mqtForKind("mqt", MqtKindKeda))

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)
		assert.Nil(t, r.getLastSeen(key), "NotFound should drop the last-seen entry")
	})

	t.Run("keda to fission transition tears down and re-caches", func(t *testing.T) {
		t.Parallel()
		// Cache now holds a fission-kind MQT; last-seen says it was keda.
		r, _ := newTestScalerReconciler(t, mqtForKind("mqt", MqtKindFission))
		r.setLastSeen(key, mqtForKind("mqt", MqtKindKeda))

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)
		last := r.getLastSeen(key)
		require.NotNil(t, last)
		assert.Equal(t, MqtKindFission, last.Spec.MqtKind, "last-seen should advance to the fission spec after teardown")
	})

	t.Run("fission to keda transition creates the scaled object", func(t *testing.T) {
		t.Parallel()
		// Cache holds a keda-kind MQT; last-seen says it was fission.
		r, kc := newTestScalerReconciler(t, mqtForKind("mqt", MqtKindKeda))
		r.setLastSeen(key, mqtForKind("mqt", MqtKindFission))

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)

		exists, err := getScaledObject(t, kc)
		require.NoError(t, err)
		assert.True(t, exists, "fission->keda transition should create a ScaledObject")
		last := r.getLastSeen(key)
		require.NotNil(t, last)
		assert.Equal(t, MqtKindKeda, last.Spec.MqtKind)
	})

	t.Run("non-secret update on a secret-bearing trigger keeps the AuthenticationRef", func(t *testing.T) {
		t.Parallel()
		secret := &corev1.Secret{
			Name: "kafka-secret", Namespace: metav1.NamespaceDefault,
			Data: map[string][]byte{"password": []byte("s3cr3t")},
		}
		mqt := mqtForKind("mqt", MqtKindKeda)
		mqt.Spec.Secret = "kafka-secret"

		kc := kedafake.NewSimpleClientset()
		r := newScalerReconciler(
			loggerfactory.GetLogger(),
			crfake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(mqt).Build(),
			kc,
			k8sfake.NewClientset(secret),
			"http://router.fission",
		)

		// First reconcile creates the ScaledObject with its AuthenticationRef.
		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)

		// Change a NON-secret field (max replicas) and re-reconcile. The secret is
		// unchanged, so the update path must still carry the AuthenticationRef
		// through to the ScaledObject instead of stripping it.
		cur := &fv1.MessageQueueTrigger{}
		require.NoError(t, r.client.Get(t.Context(), key, cur))
		newMax := int32(7)
		cur.Spec.MaxReplicaCount = &newMax
		require.NoError(t, r.client.Update(t.Context(), cur))

		_, err = r.Reconcile(t.Context(), req)
		require.NoError(t, err)

		so, err := kc.KedaV1alpha1().ScaledObjects(metav1.NamespaceDefault).Get(t.Context(), "mqt", metav1.GetOptions{})
		require.NoError(t, err)
		require.Len(t, so.Spec.Triggers, 1)
		require.NotNil(t, so.Spec.Triggers[0].AuthenticationRef, "AuthenticationRef must survive a non-secret update")
		assert.Equal(t, authTriggerName("mqt"), so.Spec.Triggers[0].AuthenticationRef.Name)
	})

	t.Run("rollback on scaledobject failure does not delete a pre-existing deployment", func(t *testing.T) {
		t.Parallel()
		mqt := mqtForKind("mqt", MqtKindKeda)
		// The connector already exists from a prior run.
		preExisting := &appsv1.Deployment{
			OwnerReferences: []metav1.OwnerReference{newOwnerReference(mqt.Name, mqt.UID)},
			Name:            "mqt", Namespace: metav1.NamespaceDefault,
		}
		kube := k8sfake.NewClientset(preExisting)
		keda := kedafake.NewSimpleClientset()
		// Force the ScaledObject create to fail with a non-AlreadyExists error,
		// triggering the rollback path.
		keda.PrependReactor("create", "scaledobjects", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("boom")
		})

		err := reconcileKedaObjects(t.Context(), loggerfactory.GetLogger(), keda, kube, mqt, "http://router.fission")
		require.ErrorContains(t, err, "boom")

		// The pre-existing Deployment must NOT be rolled back: this call did not
		// create it, so deleting it would tear down a live connector.
		_, gerr := kube.AppsV1().Deployments(metav1.NamespaceDefault).Get(t.Context(), "mqt", metav1.GetOptions{})
		assert.NoError(t, gerr, "rollback must not delete a Deployment it did not create")
	})
}

func TestScalerReplacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	original := mqtForKind("orders", MqtKindKeda)
	original.Generation = 1
	r, kc := newTestScalerReconciler(t, original)
	key := client.ObjectKeyFromObject(original)
	req := ctrl.Request{NamespacedName: key}
	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, r.client.Delete(ctx, original))
	replacement := original.DeepCopy()
	replacement.ResourceVersion = ""
	replacement.UID = "replacement"
	require.NoError(t, r.client.Create(ctx, replacement))

	// The old owner's resources still occupy both names.
	_, err = r.Reconcile(ctx, req)
	require.Error(t, err)
	assert.Nil(t, r.getLastSeen(key))
	deployments := r.kubeClient.AppsV1().Deployments(key.Namespace)
	objects := kc.KedaV1alpha1().ScaledObjects(key.Namespace)
	dep, err := deployments.Get(ctx, key.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, dep.OwnerReferences, 1)
	assert.Equal(t, original.UID, dep.OwnerReferences[0].UID)
	// Simulate garbage collection in two steps.
	require.NoError(t, deployments.Delete(ctx, key.Name, metav1.DeleteOptions{}))
	_, err = r.Reconcile(ctx, req)
	require.Error(t, err)
	require.NoError(t, objects.Delete(ctx, key.Name, metav1.DeleteOptions{}))
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, replacement.UID, r.getLastSeen(key).UID)
	dep, err = deployments.Get(ctx, key.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, replacement.UID, dep.OwnerReferences[0].UID)
	so, err := objects.Get(ctx, key.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, replacement.UID, so.OwnerReferences[0].UID)
}

func TestScalerSpecChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tr := mqtForKind("orders", MqtKindKeda)
	tr.Spec.Metadata = map[string]string{"obsolete": "old"}
	tr.Spec.ErrorTopic = "old"
	r, kc := newTestScalerReconciler(t, tr)
	key := client.ObjectKeyFromObject(tr)
	req := ctrl.Request{NamespacedName: key}
	reconcile := func() {
		t.Helper()
		_, err := r.Reconcile(ctx, req)
		require.NoError(t, err)
	}
	reconcile()
	deps := r.kubeClient.AppsV1().Deployments(key.Namespace)
	auth := kc.KedaV1alpha1().TriggerAuthentications(key.Namespace)
	scalers := kc.KedaV1alpha1().ScaledObjects(key.Namespace)
	dep, err := deps.Get(ctx, key.Name, metav1.GetOptions{})
	require.NoError(t, err)
	replicas := int32(6)
	dep.Spec.Replicas = &replicas
	_, err = deps.Update(ctx, dep, metav1.UpdateOptions{})
	require.NoError(t, err)
	_, err = r.kubeClient.CoreV1().Secrets(key.Namespace).Create(ctx, &corev1.Secret{
		Name: "source", Namespace: key.Namespace, Data: map[string][]byte{"clientID": nil},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	require.NoError(t, r.client.Get(ctx, key, tr))
	tr.Spec.Secret = "source"
	tr.Spec.ErrorTopic = ""
	tr.Spec.Metadata = map[string]string{"region": "east"}
	tr.Spec.PollingInterval = nil
	require.NoError(t, r.client.Update(ctx, tr))
	reconcile()
	so, err := scalers.Get(ctx, key.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, so.Spec.Triggers, 1)
	assert.Nil(t, so.Spec.PollingInterval)
	assert.Equal(t, tr.Spec.Metadata, so.Spec.Triggers[0].Metadata)
	require.NotNil(t, so.Spec.Triggers[0].AuthenticationRef)
	assert.Equal(t, authTriggerName(key.Name), so.Spec.Triggers[0].AuthenticationRef.Name)
	_, err = auth.Get(ctx, authTriggerName(key.Name), metav1.GetOptions{})
	require.NoError(t, err)
	dep, err = deps.Get(ctx, key.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, &replicas, dep.Spec.Replicas)
	env := dep.Spec.Template.Spec.Containers[0].Env
	assert.Contains(t, env, corev1.EnvVar{Name: "ERROR_TOPIC"})
	assert.Contains(t, env, corev1.EnvVar{Name: "REGION", Value: "east"})
	assert.NotContains(t, env, corev1.EnvVar{Name: "OBSOLETE", Value: "old"})
	tr.Spec.Secret = ""
	require.NoError(t, r.client.Update(ctx, tr))
	reconcile()
	so, err = scalers.Get(ctx, key.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Nil(t, so.Spec.Triggers[0].AuthenticationRef)
	_, err = auth.Get(ctx, authTriggerName(key.Name), metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err))
	dep, err = deps.Get(ctx, key.Name, metav1.GetOptions{})
	require.NoError(t, err)
	for _, v := range dep.Spec.Template.Spec.Containers[0].Env {
		assert.Nil(t, v.ValueFrom)
	}
}

func TestScalerCleanupOwnership(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tr := mqtForKind("orders", MqtKindFission)
	r, _ := newTestScalerReconciler(t, tr)
	kube := k8sfake.NewClientset()
	r.kubeClient = kube
	deps := kube.AppsV1().Deployments(tr.Namespace)
	dep, err := deps.Create(ctx, &appsv1.Deployment{
		Name: tr.Name, Namespace: tr.Namespace, UID: "child",
		OwnerReferences: []metav1.OwnerReference{newOwnerReference(tr.Name, "previous")},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	key := client.ObjectKeyFromObject(tr)
	req := ctrl.Request{NamespacedName: key}
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	dep, err = deps.Get(ctx, dep.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, types.UID("previous"), dep.OwnerReferences[0].UID)
	dep.OwnerReferences = []metav1.OwnerReference{newOwnerReference(tr.Name, tr.UID)}
	dep, err = deps.Update(ctx, dep, metav1.UpdateOptions{})
	require.NoError(t, err)
	r.forgetLastSeen(key)
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	_, err = deps.Get(ctx, dep.Name, metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err))
	for _, a := range kube.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok && a.GetVerb() == "delete" {
			pre := d.GetDeleteOptions().Preconditions
			require.NotNil(t, pre)
			assert.Equal(t, &dep.UID, pre.UID)
			assert.Equal(t, &dep.ResourceVersion, pre.ResourceVersion)
			return
		}
	}
	t.Fatal("missing guarded deletion")
}

func TestScalerRepairsMissingResources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tr := mqtForKind("orders", MqtKindKeda)
	tr.Spec.Secret = "source"
	r, kc := newTestScalerReconciler(t, tr)
	_, err := r.kubeClient.CoreV1().Secrets(tr.Namespace).Create(ctx, &corev1.Secret{
		Name: tr.Spec.Secret, Namespace: tr.Namespace, Data: map[string][]byte{"clientID": nil},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(tr)}
	check := func() {
		t.Helper()
		res, err := r.Reconcile(ctx, req)
		require.NoError(t, err)
		assert.Positive(t, res.RequeueAfter, "the next check must not depend on a trigger edit")
	}
	check()
	kube, ok := r.kubeClient.(*k8sfake.Clientset)
	require.True(t, ok)
	kube.ClearActions()
	kc.ClearActions()
	check()
	for _, a := range append(kube.Actions(), kc.Actions()...) {
		require.Equal(t, "get", a.GetVerb())
		assert.NotEqual(t, "secrets", a.GetResource().Resource)
	}
	dep := r.kubeClient.AppsV1().Deployments(tr.Namespace)
	scaler := kc.KedaV1alpha1().ScaledObjects(tr.Namespace)
	auth := kc.KedaV1alpha1().TriggerAuthentications(tr.Namespace)
	require.NoError(t, dep.Delete(ctx, tr.Name, metav1.DeleteOptions{}))
	// The workqueue needs the error to retry a failed check.
	transient := errors.New("temporary API failure")
	fail := true
	kube.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		if fail {
			fail = false
			return true, nil, transient
		}
		return false, nil, nil
	})
	_, err = r.Reconcile(ctx, req)
	require.ErrorIs(t, err, transient)
	check()
	_, err = dep.Get(ctx, tr.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.NoError(t, scaler.Delete(ctx, tr.Name, metav1.DeleteOptions{}))
	check()
	_, err = scaler.Get(ctx, tr.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.NoError(t, auth.Delete(ctx, authTriggerName(tr.Name), metav1.DeleteOptions{}))
	check()
	_, err = auth.Get(ctx, authTriggerName(tr.Name), metav1.GetOptions{})
	require.NoError(t, err)
	require.NoError(t, r.client.Delete(ctx, tr))
	res, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.Zero(t, res.RequeueAfter)
}

func TestScalerStopsChecksAfterOffboarding(t *testing.T) {
	t.Setenv("FISSION_TENANCY_MODE", "dynamic")
	tr := mqtForKind("orders", MqtKindKeda)
	tr.Namespace = "scaler-offboarding"
	resolver := utils.DefaultNSResolver()
	require.False(t, resolver.IsTenant(tr.Namespace))
	resolver.AddTenant(tr.Namespace)
	t.Cleanup(func() { resolver.RemoveTenant(tr.Namespace) })
	r, kc := newTestScalerReconciler(t, tr)
	key := client.ObjectKeyFromObject(tr)
	req := ctrl.Request{NamespacedName: key}
	res, err := r.Reconcile(t.Context(), req)
	require.NoError(t, err)
	require.Positive(t, res.RequeueAfter)
	resolver.RemoveTenant(tr.Namespace)
	kc.ClearActions()
	kube, ok := r.kubeClient.(*k8sfake.Clientset)
	require.True(t, ok)
	kube.ClearActions()
	res, err = r.Reconcile(t.Context(), req)
	require.NoError(t, err)
	assert.Zero(t, res.RequeueAfter)
	assert.Nil(t, r.getLastSeen(key))
	assert.Empty(t, kube.Actions())
	assert.Empty(t, kc.Actions())
}
