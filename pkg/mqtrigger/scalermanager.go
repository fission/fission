// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mqtrigger

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/go-logr/logr"
	kedav1alpha1 "github.com/kedacore/keda/v2/apis/keda/v1alpha1"
	kedaClient "github.com/kedacore/keda/v2/pkg/generated/clientset/versioned"
	"golang.org/x/sync/errgroup"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/controller"
	"github.com/fission/fission/pkg/crd"
	"github.com/fission/fission/pkg/executor/util"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/crmanager"
)

var (
	matchFirstCap = regexp.MustCompile("(.)([A-Z][a-z]+)")
	matchAllCap   = regexp.MustCompile("([a-z0-9])([A-Z])")
)

// scalerReconcileConcurrency lets independent keda-kind MessageQueueTriggers
// reconcile their KEDA objects in parallel, matching the per-trigger goroutine
// fan-out the old AddFunc/UpdateFunc handler used.
const scalerReconcileConcurrency = 4

// StartScalerManager watches for changes in MessageQueueTrigger and,
// Based on changes, it Creates, Updates and Deletes Objects of Kind ScaledObjects, AuthenticationTriggers and Deployments.
//
// routerURL is propagated as the HTTP_ENDPOINT env var on KEDA-managed
// connector deployments. The fission-bundle entrypoint resolves
// ROUTER_INTERNAL_URL from the environment before invoking this
// function, so KEDA connectors point at the router's internal
// listener (where /fission-function/... lives after
// GHSA-3g33-6vg6-27m8). KEDA connector images sourced from upstream do
// not currently sign their requests, so deployments that enable both
// KEDA scalers and the HMAC verifier on the router need connector
// images that have been updated to sign — operators should either
// keep FISSION_INTERNAL_AUTH_SECRET unset (rely on NetworkPolicy for
// isolation, which still gates port 8889 to fission-bundle pods only)
// or build signing-aware connector images. This is a documented
// rollout caveat for advisory 4.
func StartScalerManager(ctx context.Context, clientGen crd.ClientGeneratorInterface, logger logr.Logger, _ *errgroup.Group, routerURL string) error {
	fissionClient, err := clientGen.GetFissionClient()
	if err != nil {
		return fmt.Errorf("failed to get fission client: %w", err)
	}
	kubeClient, err := clientGen.GetKubernetesClient()
	if err != nil {
		return fmt.Errorf("failed to get kubernetes client: %w", err)
	}
	kedaClient, err := clientGen.GetKedaClient()
	if err != nil {
		return fmt.Errorf("failed to get keda client: %w", err)
	}
	restConfig, err := clientGen.GetRestConfig()
	if err != nil {
		return fmt.Errorf("failed to get rest config: %w", err)
	}

	err = crd.WaitForFunctionCRDs(ctx, logger, fissionClient)
	if err != nil {
		return fmt.Errorf("error waiting for CRDs: %w", err)
	}

	// Active-passive HA via native controller-runtime leader election: only the
	// elected leader reconciles KEDA ScaledObjects, so two replicas don't race
	// on the same objects. No-op when LEADER_ELECTION_ENABLED is unset
	// (single-replica default). The reconciler watches MessageQueueTriggers
	// through the Manager's namespace-scoped cache (FissionCacheOptions),
	// reproducing the per-namespace informers this subsystem used before and
	// keeping RBAC unchanged. A distinct lock name keeps this leader election
	// independent of the --mqt subsystem's ("fission-mqtrigger").
	crMgr, err := crmanager.NewLeaderElectedWithContext(ctx, restConfig, "fission-mqt-keda-scaler", logger)
	if err != nil {
		return err
	}

	r := newScalerReconciler(logger, crMgr.GetClient(), kedaClient, kubeClient, routerURL)
	if err := controller.RegisterTenantScopedWithPredicates(crMgr, &fv1.MessageQueueTrigger{}, r,
		"mqt-keda-scaler", scalerReconcileConcurrency, controller.GenerationOrUIDChanged()); err != nil {
		return fmt.Errorf("error registering mqt keda scaler reconciler: %w", err)
	}
	return crMgr.Start(ctx)
}

func toEnvVar(str string) string {
	envVar := matchFirstCap.ReplaceAllString(str, "${1}_${2}")
	envVar = matchAllCap.ReplaceAllString(envVar, "${1}_${2}")
	return strings.ToUpper(envVar)
}

func getEnvVarlist(ctx context.Context, mqt *fv1.MessageQueueTrigger, routerURL string, kubeClient kubernetes.Interface) ([]apiv1.EnvVar, error) {
	// RFC-0025: append the alias/version suffix when the reference carries
	// one; resolution stays entirely router-side.
	url := routerURL + "/" + strings.TrimPrefix(utils.UrlForFunctionReference(mqt.Spec.FunctionReference, mqt.Namespace), "/")
	envVars := []apiv1.EnvVar{
		{
			Name:  "TOPIC",
			Value: mqt.Spec.Topic,
		},
		{
			Name:  "HTTP_ENDPOINT",
			Value: url,
		},
		{
			Name:  "ERROR_TOPIC",
			Value: mqt.Spec.ErrorTopic,
		},
		{
			Name:  "RESPONSE_TOPIC",
			Value: mqt.Spec.ResponseTopic,
		},
		{
			Name:  "SOURCE_NAME",
			Value: mqt.Name,
		},
		{
			Name:  "MAX_RETRIES",
			Value: strconv.Itoa(mqt.Spec.MaxRetries),
		},
		{
			Name:  "CONTENT_TYPE",
			Value: mqt.Spec.ContentType,
		},
	}
	// Metadata often repeats TOPIC. Emit each name once, preserving the
	// effective precedence of secret references over metadata over defaults.
	// The router destination always comes from the function reference.
	positions := make(map[string]int, len(envVars))
	for i, v := range envVars {
		positions[v.Name] = i
	}
	setEnv := func(v apiv1.EnvVar) {
		if v.Name == "HTTP_ENDPOINT" {
			return
		}
		if i, ok := positions[v.Name]; ok {
			envVars[i] = v
			return
		}
		positions[v.Name] = len(envVars)
		envVars = append(envVars, v)
	}
	for _, key := range slices.Sorted(maps.Keys(mqt.Spec.Metadata)) {
		value := mqt.Spec.Metadata[key]
		setEnv(apiv1.EnvVar{
			Name:  toEnvVar(key),
			Value: value,
		})
	}

	// Add Auth Fields. SECURITY: emit secret-derived env vars as
	// SecretKeyRef rather than materializing literal values into the
	// Deployment spec. The connector pod resolves the values at start
	// time via its own ServiceAccount, restoring the Kubernetes-RBAC
	// boundary on secret reads. The controller still calls Secrets().Get
	// to enumerate the keys it must surface as env vars (so the response
	// body, including secret values, briefly transits controller memory),
	// but the values are NOT written into the Deployment object and are
	// NOT logged. See GHSA-7m8x-qg2j-4m3v.
	secretName := mqt.Spec.Secret
	if len(secretName) > 0 {
		secret, err := kubeClient.CoreV1().Secrets(mqt.Namespace).Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		for _, key := range slices.Sorted(maps.Keys(secret.Data)) {
			setEnv(apiv1.EnvVar{
				Name: toEnvVar(key),
				ValueFrom: &apiv1.EnvVarSource{
					SecretKeyRef: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{Name: secretName},
						Key:                  key,
					},
				},
			})
		}
	}
	return envVars, nil
}

// scalerResource is the common subset of the generated Kubernetes and KEDA clients.
type scalerResource[T metav1.Object] interface {
	Get(context.Context, string, metav1.GetOptions) (T, error)
	Create(context.Context, T, metav1.CreateOptions) (T, error)
	Update(context.Context, T, metav1.UpdateOptions) (T, error)
	Delete(context.Context, string, metav1.DeleteOptions) error
}

func ownedByTrigger(obj metav1.Object, tr *fv1.MessageQueueTrigger) bool {
	refs := obj.GetOwnerReferences()
	return tr.UID != "" && len(refs) == 1 && refs[0].UID == tr.UID && refs[0].Name == tr.Name &&
		refs[0].Kind == MqtKind && refs[0].APIVersion == MqtAPIVersion
}

// Read before writing. A previous trigger's objects can survive until GC
// catches up. Never adopt them or count them as a successful reconcile.
// Return a rollback action only for an object created by this attempt.
func ensureResource[T metav1.Object](ctx context.Context, api scalerResource[T], tr *fv1.MessageQueueTrigger, want T, apply func(T, T)) (func() error, error) {
	current, err := api.Get(ctx, want.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		created, err := api.Create(ctx, want, metav1.CreateOptions{})
		if err != nil {
			return nil, err
		}
		return func() error { return removeResource(ctx, api, created) }, nil
	}
	if err != nil {
		return nil, err
	}
	if !ownedByTrigger(current, tr) || current.GetDeletionTimestamp() != nil {
		return nil, fmt.Errorf("cannot reconcile %T %s/%s: different owner or deletion in progress", current, tr.Namespace, want.GetName())
	}
	// Keep live metadata, including resourceVersion, finalizers and labels.
	apply(current, want)
	_, err = api.Update(ctx, current, metav1.UpdateOptions{})
	return nil, err
}

func removeResource[T metav1.Object](ctx context.Context, api scalerResource[T], obj T) error {
	uid, rv := obj.GetUID(), obj.GetResourceVersion()
	opts := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv}}
	if _, ok := any(obj).(*appsv1.Deployment); ok {
		policy := metav1.DeletePropagationForeground
		opts.PropagationPolicy = &policy
	}
	err := api.Delete(ctx, obj.GetName(), opts)
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func removeOwned[T metav1.Object](ctx context.Context, api scalerResource[T], tr *fv1.MessageQueueTrigger, name string) error {
	current, err := api.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !ownedByTrigger(current, tr) || current.GetDeletionTimestamp() != nil {
		return nil
	}
	return removeResource(ctx, api, current)
}

func reconcileKedaObjects(ctx context.Context, logger logr.Logger, kc kedaClient.Interface, kube kubernetes.Interface, tr *fv1.MessageQueueTrigger, routerURL string) error {
	auth := kc.KedaV1alpha1().TriggerAuthentications(tr.Namespace)
	deployments := kube.AppsV1().Deployments(tr.Namespace)
	scalers := kc.KedaV1alpha1().ScaledObjects(tr.Namespace)
	authName := authTriggerName(tr.Name)
	if tr.Spec.MqtKind != MqtKindKeda {
		return errors.Join(removeOwned(ctx, scalers, tr, tr.Name), removeOwned(ctx, deployments, tr, tr.Name), removeOwned(ctx, auth, tr, authName))
	}
	dep, err := getDeploymentSpec(ctx, logger, tr, routerURL, kube)
	if err != nil {
		return err
	}
	var undoAuth func() error
	ref := ""
	if tr.Spec.Secret != "" {
		ref = authName
		desired, err := getAuthTriggerSpec(ctx, tr, ref, kube)
		if err != nil {
			return err
		}
		undoAuth, err = ensureResource(ctx, auth, tr, desired, func(cur, want *kedav1alpha1.TriggerAuthentication) { cur.Spec = want.Spec })
		if err != nil {
			return err
		}
	}
	undoDep, err := ensureResource(ctx, deployments, tr, dep, func(cur, want *appsv1.Deployment) {
		// KEDA controls replicas. Keep the selector and rollout settings.
		cur.Spec.Template = want.Spec.Template
	})
	if err == nil {
		_, err = ensureResource(ctx, scalers, tr, getScaledObject(tr, ref), func(cur, want *kedav1alpha1.ScaledObject) { cur.Spec = want.Spec })
	}
	if err != nil {
		if undoDep != nil {
			err = errors.Join(err, undoDep())
		}
		if undoAuth != nil {
			err = errors.Join(err, undoAuth())
		}
		return err
	}
	if ref == "" {
		return removeOwned(ctx, auth, tr, authName)
	}
	return nil
}

func getAuthTriggerSpec(ctx context.Context, mqt *fv1.MessageQueueTrigger, authenticationRef string, kubeClient kubernetes.Interface) (*kedav1alpha1.TriggerAuthentication, error) {
	secret, err := kubeClient.CoreV1().Secrets(mqt.Namespace).Get(ctx, mqt.Spec.Secret, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	var secretTargetRefFields []kedav1alpha1.AuthSecretTargetRef
	for _, secretField := range slices.Sorted(maps.Keys(secret.Data)) {
		secretTargetRefFields = append(secretTargetRefFields, kedav1alpha1.AuthSecretTargetRef{
			Name:      mqt.Spec.Secret,
			Parameter: secretField,
			Key:       secretField,
		})
	}

	authTriggerObj := &kedav1alpha1.TriggerAuthentication{
		ObjectMeta: metav1.ObjectMeta{
			Name:            authenticationRef,
			Namespace:       mqt.Namespace,
			OwnerReferences: []metav1.OwnerReference{newOwnerReference(mqt.Name, mqt.UID)},
		},
		Spec: kedav1alpha1.TriggerAuthenticationSpec{
			SecretTargetRef: secretTargetRefFields,
		},
	}
	return authTriggerObj, nil
}

func getDeploymentSpec(ctx context.Context, logger logr.Logger, mqt *fv1.MessageQueueTrigger, routerURL string, kubeClient kubernetes.Interface) (*appsv1.Deployment, error) {
	envVars, err := getEnvVarlist(ctx, mqt, routerURL, kubeClient)
	if err != nil {
		return nil, err
	}
	imageName := fmt.Sprintf("%s_image", string(mqt.Spec.MessageQueueType))
	image := os.Getenv(strings.ToUpper(imageName))
	imagePullPolicy := utils.GetImagePullPolicy(os.Getenv("CONNECTOR_IMAGE_PULL_POLICY"))

	podSpec := &apiv1.PodSpec{
		Containers: []apiv1.Container{
			{
				Name:            mqt.Name,
				Image:           image,
				ImagePullPolicy: imagePullPolicy,
				Env:             envVars,
			},
		},
	}
	// SECURITY: only an allowlist of PodSpec fields from the user-supplied
	// mqt.Spec.PodSpec is honoured. Image/Command/Args/Env/Volumes/etc. are
	// dropped here; the validating webhook rejects them at admission time
	// so a normally-configured cluster never reaches this branch with bad
	// input. See GHSA-7m8x-qg2j-4m3v.
	mergedSpec, dropped := util.MergeAllowedPodSpecFields(podSpec, mqt.Spec.PodSpec)
	if len(dropped) > 0 {
		logger.Info("dropped disallowed PodSpec fields from MessageQueueTrigger",
			"trigger", mqt.Name, "namespace", mqt.Namespace, "dropped", dropped)
	}
	podSpec = mergedSpec

	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: mqt.Name,
			Labels: map[string]string{
				"app": mqt.Name,
			},
			OwnerReferences: []metav1.OwnerReference{newOwnerReference(mqt.Name, mqt.UID)},
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					"app": mqt.Name,
				},
			},
			Template: apiv1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"app": mqt.Name,
					},
				},
				Spec: *podSpec,
			},
		},
	}, nil
}

func getScaledObject(mqt *fv1.MessageQueueTrigger, authenticationRef string) *kedav1alpha1.ScaledObject {
	trigger := kedav1alpha1.ScaleTriggers{
		Type:     string(mqt.Spec.MessageQueueType),
		Metadata: mqt.Spec.Metadata,
	}
	// Only attach an AuthenticationRef for secret-bearing triggers. An
	// empty-named ref (authenticationRef == "") is meaningless to KEDA and would
	// dangle a reference to a nonexistent TriggerAuthentication.
	if authenticationRef != "" {
		trigger.AuthenticationRef = &kedav1alpha1.AuthenticationRef{Name: authenticationRef}
	}
	return &kedav1alpha1.ScaledObject{
		ObjectMeta: metav1.ObjectMeta{
			Name:            mqt.Name,
			Namespace:       mqt.Namespace,
			OwnerReferences: []metav1.OwnerReference{newOwnerReference(mqt.Name, mqt.UID)},
		},

		Spec: kedav1alpha1.ScaledObjectSpec{
			CooldownPeriod:  mqt.Spec.CooldownPeriod,
			MaxReplicaCount: mqt.Spec.MaxReplicaCount,
			MinReplicaCount: mqt.Spec.MinReplicaCount,
			PollingInterval: mqt.Spec.PollingInterval,
			ScaleTargetRef: &kedav1alpha1.ScaleTarget{
				Name: mqt.Name,
			},
			Triggers: []kedav1alpha1.ScaleTriggers{trigger},
		},
	}
}
