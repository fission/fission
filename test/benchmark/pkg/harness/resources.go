// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package harness

import (
	"context"
	"fmt"
	"net/http"
	"time"

	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

type scopedClient[T metav1.Object] interface {
	Create(context.Context, T, metav1.CreateOptions) (T, error)
	Delete(context.Context, string, metav1.DeleteOptions) error
}

// Capture the server-assigned identity before returning to the scenario.
// Status updates can change resourceVersion during a run. A same-name
// replacement has a different UID and must survive detached cleanup.
func createScoped[T metav1.Object](ctx context.Context, s *Scope, kind string, c scopedClient[T], obj T) (T, error) {
	created, err := c.Create(ctx, obj, metav1.CreateOptions{})
	if err != nil {
		return created, fmt.Errorf("create %s %q: %w", kind, obj.GetName(), err)
	}
	name, uid := created.GetName(), created.GetUID()
	if uid == "" {
		return created, fmt.Errorf("missing UID for %s %q", kind, name)
	}
	s.addCleanup(kind+" "+name, func(ctx context.Context) error {
		return ignoreNotFound(c.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}))
	})
	return created, nil
}

// EnvOptions describes a benchmark environment.
type EnvOptions struct {
	Name     string
	Image    string // runtime image (required)
	Builder  string // optional builder image
	Version  int    // env contract version; default 2
	Poolsize int    // poolmgr warm pool; default 3

	MinCPU, MaxCPU       int   // millicores; 0 omits
	MinMemory, MaxMemory int   // MiB; 0 omits
	GracePeriod          int64 // seconds; 0 omits (CRD default applies), it does NOT request an explicit zero-second drain
}

// CreateEnv creates an Environment and registers its cleanup.
func (s *Scope) CreateEnv(ctx context.Context, o EnvOptions) error {
	ns := s.env.Namespace
	if o.Version == 0 {
		o.Version = 2
	}
	if o.Poolsize == 0 {
		o.Poolsize = 3
	}
	env := &fv1.Environment{
		ObjectMeta: metav1.ObjectMeta{Name: o.Name, Namespace: ns},
		Spec: fv1.EnvironmentSpec{
			Version:   o.Version,
			Runtime:   fv1.Runtime{Image: o.Image},
			Poolsize:  o.Poolsize,
			Resources: resourceRequirements(o.MinCPU, o.MaxCPU, o.MinMemory, o.MaxMemory),
		},
	}
	// On the pointer field an unconditional &o.GracePeriod would turn the
	// zero value of an unset option into an EXPLICIT zero-second (instant
	// kill) drain window; leave nil so the CRD default (90) applies.
	if o.GracePeriod > 0 {
		env.Spec.TerminationGracePeriod = new(o.GracePeriod)
	}
	if o.Builder != "" {
		// Command must mirror the CLI default ("build", resolved on the builder
		// image's PATH): with an empty command the builder falls back to /build,
		// which the env builder images don't ship.
		env.Spec.Builder = fv1.Builder{Image: o.Builder, Command: "build"}
	}
	_, err := createScoped(ctx, s, "environment", s.env.Clients.Fission.CoreV1().Environments(ns), env)
	return err
}

// FunctionOptions describes a code (literal-package) function.
type FunctionOptions struct {
	Name         string
	Env          string
	Code         []byte // literal deployment archive (raw, < 256KiB)
	Entrypoint   string // FunctionName in the package ref (e.g. "main")
	ExecutorType fv1.ExecutorType

	MinScale, MaxScale     int // newdeploy/container only
	TargetCPUPercent       int // newdeploy HPA target; 0 omits
	Concurrency            int // default 500
	RequestsPerPod         int // default 1
	FunctionTimeout        int // seconds; default 60
	MinCPU, MaxCPU         int
	MinMemory, MaxMemory   int
	ProvisionedConcurrency int // when >0, sets Spec.ProvisionedConcurrency.Target (poolmgr only RFC-0026)

	// Secrets/ConfigMaps name objects (in the function namespace) the function
	// references; the caller is responsible for creating them (see
	// Scope.CreateSecret / Scope.CreateConfigMap). They drive the executor's
	// per-reference pre-flight existence check on the specialization path.
	Secrets    []string
	ConfigMaps []string
}

// CreateCodeFunction creates a literal Package and a Function referencing it,
// registering both cleanups (function first so it is deleted before its package).
func (s *Scope) CreateCodeFunction(ctx context.Context, o FunctionOptions) error {
	ns := s.env.Namespace
	if o.ExecutorType == "" {
		o.ExecutorType = fv1.ExecutorTypePoolmgr
	}
	if o.MaxScale == 0 {
		o.MaxScale = 1
	}
	if o.Concurrency == 0 {
		o.Concurrency = 500
	}
	if o.RequestsPerPod == 0 {
		o.RequestsPerPod = 1
	}
	if o.FunctionTimeout == 0 {
		o.FunctionTimeout = 60
	}

	pkgName := resourceName(o.Name + "-pkg")
	pkg := &fv1.Package{
		ObjectMeta: metav1.ObjectMeta{Name: pkgName, Namespace: ns},
		Spec: fv1.PackageSpec{
			Environment: fv1.EnvironmentReference{Namespace: ns, Name: o.Env},
			Deployment:  fv1.Archive{Type: fv1.ArchiveTypeLiteral, Literal: o.Code},
		},
		// Older webhooks validate the submitted status. Modern CRDs strip
		// it on create and the builder manager initializes it.
		Status: fv1.PackageStatus{BuildStatus: fv1.BuildStatusNone},
	}
	created, err := createScoped(ctx, s, "package", s.env.Clients.Fission.CoreV1().Packages(ns), pkg)
	if err != nil {
		return err
	}
	// The fetcher requires terminal status. Do not race the controller
	// with a second status writer or start timing an unready package.
	if _, err := s.env.WaitForPackageBuild(ctx, created, 30*time.Second); err != nil {
		return fmt.Errorf("waiting for deployment package %q: %w", pkgName, err)
	}

	fn := &fv1.Function{
		ObjectMeta: metav1.ObjectMeta{Name: o.Name, Namespace: ns},
		Spec: fv1.FunctionSpec{
			Environment: fv1.EnvironmentReference{Namespace: ns, Name: o.Env},
			Package: fv1.FunctionPackageRef{
				PackageRef:   fv1.PackageRef{Namespace: ns, Name: pkgName},
				FunctionName: o.Entrypoint,
			},
			InvokeStrategy: fv1.InvokeStrategy{
				StrategyType: fv1.StrategyTypeExecution,
				ExecutionStrategy: fv1.ExecutionStrategy{
					ExecutorType:     o.ExecutorType,
					MinScale:         o.MinScale,
					MaxScale:         o.MaxScale,
					TargetCPUPercent: o.TargetCPUPercent,
				},
			},
			Resources:       resourceRequirements(o.MinCPU, o.MaxCPU, o.MinMemory, o.MaxMemory),
			FunctionTimeout: o.FunctionTimeout,
			Concurrency:     o.Concurrency,
			RequestsPerPod:  o.RequestsPerPod,
		},
	}
	if o.ProvisionedConcurrency > 0 {
		fn.Spec.ProvisionedConcurrency = &fv1.ProvisionedConcurrencyConfig{Target: o.ProvisionedConcurrency}
	}
	for _, name := range o.Secrets {
		fn.Spec.Secrets = append(fn.Spec.Secrets, fv1.SecretReference{Namespace: ns, Name: name})
	}
	for _, name := range o.ConfigMaps {
		fn.Spec.ConfigMaps = append(fn.Spec.ConfigMaps, fv1.ConfigMapReference{Namespace: ns, Name: name})
	}
	_, err = createScoped(ctx, s, "function", s.env.Clients.Fission.CoreV1().Functions(ns), fn)
	return err
}

// CreateSecret creates an opaque Secret in the scope namespace and registers its
// cleanup. Scenarios use it to exercise the executor's per-reference existence
// check on the cold-start path (see FunctionOptions.Secrets).
func (s *Scope) CreateSecret(ctx context.Context, name string, data map[string]string) error {
	ns := s.env.Namespace
	sec := &apiv1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Type:       apiv1.SecretTypeOpaque,
		StringData: data,
	}
	_, err := createScoped(ctx, s, "secret", s.env.Clients.Kube.CoreV1().Secrets(ns), sec)
	return err
}

// CreateConfigMap creates a ConfigMap in the scope namespace and registers its
// cleanup (the ConfigMap counterpart to CreateSecret).
func (s *Scope) CreateConfigMap(ctx context.Context, name string, data map[string]string) error {
	ns := s.env.Namespace
	cm := &apiv1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Data:       data,
	}
	_, err := createScoped(ctx, s, "configmap", s.env.Clients.Kube.CoreV1().ConfigMaps(ns), cm)
	return err
}

// RouteOptions describes an HTTPTrigger.
type RouteOptions struct {
	Name            string
	Function        string         // single-function route
	FunctionWeights map[string]int // canary route (overrides Function)
	URL             string
	Methods         []string // allowed HTTP methods; defaults to [GET]
}

func (o RouteOptions) allowedMethods() []string {
	if len(o.Methods) == 0 {
		return []string{http.MethodGet}
	}
	return o.Methods
}

// CreateRoute creates an HTTPTrigger and registers its cleanup.
func (s *Scope) CreateRoute(ctx context.Context, o RouteOptions) error {
	ns := s.env.Namespace
	methods := o.allowedMethods()
	if o.Name == "" {
		o.Name = s.Name("route")
	}
	ref := fv1.FunctionReference{}
	if len(o.FunctionWeights) > 0 {
		ref.Type = fv1.FunctionReferenceTypeFunctionWeights
		ref.FunctionWeights = o.FunctionWeights
	} else {
		ref.Type = fv1.FunctionReferenceTypeFunctionName
		ref.Name = o.Function
	}
	trigger := &fv1.HTTPTrigger{
		ObjectMeta: metav1.ObjectMeta{Name: o.Name, Namespace: ns},
		Spec: fv1.HTTPTriggerSpec{
			RelativeURL:       o.URL,
			Method:            methods[0],
			Methods:           methods,
			FunctionReference: ref,
		},
	}
	_, err := createScoped(ctx, s, "httptrigger", s.env.Clients.Fission.CoreV1().HTTPTriggers(ns), trigger)
	return err
}

func resourceRequirements(minCPU, maxCPU, minMem, maxMem int) apiv1.ResourceRequirements {
	rr := apiv1.ResourceRequirements{Requests: apiv1.ResourceList{}, Limits: apiv1.ResourceList{}}
	if minCPU > 0 {
		rr.Requests[apiv1.ResourceCPU] = *resource.NewMilliQuantity(int64(minCPU), resource.DecimalSI)
	}
	if maxCPU > 0 {
		rr.Limits[apiv1.ResourceCPU] = *resource.NewMilliQuantity(int64(maxCPU), resource.DecimalSI)
	}
	if minMem > 0 {
		rr.Requests[apiv1.ResourceMemory] = *resource.NewQuantity(int64(minMem)*1024*1024, resource.BinarySI)
	}
	if maxMem > 0 {
		rr.Limits[apiv1.ResourceMemory] = *resource.NewQuantity(int64(maxMem)*1024*1024, resource.BinarySI)
	}
	return rr
}

func ignoreNotFound(err error) error {
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
