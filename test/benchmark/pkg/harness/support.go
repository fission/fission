// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package harness

import (
	"context"
	"fmt"
	"reflect"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/wait"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// Defer registers an arbitrary cleanup with the scope, run in reverse order by
// Cleanup. Scenarios that create raw Kubernetes objects (e.g. synthetic
// Services/EndpointSlices) use this to schedule their deletion.
func (s *Scope) Defer(name string, fn func(context.Context) error) {
	s.addCleanup(name, fn)
}

// CreateSourcePackage creates a Package with a source archive for the builder to
// compile. The status subresource is left unset on Create; buildermgr derives
// "pending" from the non-empty Source and runs the build.
func (s *Scope) CreateSourcePackage(ctx context.Context, name, envName string, srcZip []byte, buildCmd string) (*fv1.Package, error) {
	ns := s.env.Namespace
	pkg := &fv1.Package{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: fv1.PackageSpec{
			Environment:  fv1.EnvironmentReference{Namespace: ns, Name: envName},
			Source:       fv1.Archive{Type: fv1.ArchiveTypeLiteral, Literal: srcZip},
			BuildCommand: buildCmd,
		},
		// A buildable package starts pending; set it on the submitted object so
		// older validating webhooks (<= v1.24) that reject an empty BuildStatus
		// accept it (the status subresource is stripped on Create regardless).
		Status: fv1.PackageStatus{BuildStatus: fv1.BuildStatusPending},
	}
	return createScoped(ctx, s, "source package", s.env.Clients.Fission.CoreV1().Packages(ns), pkg)
}

// WaitForPackageBuild follows the Package returned by Create. A source
// build writes its deployment into the spec, advancing generation. A
// literal deployment needs only a status update.
func (e *Env) WaitForPackageBuild(ctx context.Context, created *fv1.Package, timeout time.Duration) (time.Duration, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	literal := created.Spec.Source.IsEmpty()
	// Keep the original two-second sampling interval for build-time results.
	delay := wait.Backoff{Duration: 2 * time.Second}
	if literal {
		delay = wait.Backoff{Duration: 20 * time.Millisecond, Factor: 2, Steps: 6, Cap: time.Second}
	}
	check := func(pkg *fv1.Package) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if pkg.UID != created.UID || pkg.DeletionTimestamp != nil || (literal && pkg.Generation != created.Generation) ||
			pkg.Spec.BuildCommand != created.Spec.BuildCommand || pkg.Spec.Environment != created.Spec.Environment ||
			!reflect.DeepEqual(pkg.Spec.Source, created.Spec.Source) {
			return false, fmt.Errorf("package %q changed during setup", created.Name)
		}
		switch pkg.Status.BuildStatus {
		case fv1.BuildStatusSucceeded, fv1.BuildStatusNone:
			if pkg.Spec.Deployment.IsEmpty() || (!literal && pkg.Status.BuildStatus == fv1.BuildStatusNone) {
				return false, fmt.Errorf("package %q has no completed deployment", created.Name)
			}
			return true, nil
		case fv1.BuildStatusFailed:
			return false, fmt.Errorf("package %q build failed: %s", created.Name, pkg.Status.BuildLog)
		default:
			return false, nil
		}
	}
	if ok, err := check(created); ok || err != nil {
		return time.Since(start), err
	}
	packages := e.Clients.Fission.CoreV1().Packages(created.Namespace)
	err := delay.DelayFunc().Until(ctx, true, true, func(ctx context.Context) (bool, error) {
		pkg, err := packages.Get(ctx, created.Name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return check(pkg)
	})
	return time.Since(start), err
}

// CountReadyFunctionPods returns the number of Ready pods for a function, across
// all namespaces (newdeploy/poolmgr-specialized pods carry the functionName
// label). Used by autoscaling scenarios to observe replica growth.
func (e *Env) CountReadyFunctionPods(ctx context.Context, fnName string) (int, error) {
	selector := labels.SelectorFromSet(labels.Set{fv1.FUNCTION_NAME: fnName}).String()
	pods, err := e.Clients.Kube.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return 0, err
	}
	return countReady(pods.Items), nil
}
