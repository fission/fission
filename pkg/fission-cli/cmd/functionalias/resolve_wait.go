// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package functionalias

import (
	"context"
	"fmt"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/fission-cli/util"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
)

// A digest pin has no known version at write time. In both modes the
// resolver must have observed the current generation and supplied a target.
func waitForResolved(ctx context.Context, get func(context.Context) (*fv1.FunctionAlias, error), wantVersion string, interval time.Duration) error {
	check := func(ctx context.Context) (bool, error) {
		alias, err := get(ctx)
		switch {
		case err == nil:
			resolved := conditions.Find(alias.Status.Conditions, fv1.FunctionAliasConditionResolved)
			if alias.DeletionTimestamp == nil && resolved != nil && resolved.Status == metav1.ConditionTrue &&
				resolved.ObservedGeneration == alias.Generation && alias.Status.ResolvedVersion != "" &&
				(wantVersion == "" || alias.Status.ResolvedVersion == wantVersion) {
				return true, nil
			}
		case !kerrors.IsNotFound(err):
			return false, err
		}
		return false, nil
	}

	if err := util.PollUntil(ctx, interval, check); err != nil {
		if util.PollEnded(err) {
			return fmt.Errorf("%s waiting for alias to resolve%s: %w", util.PollDeadlineVerb(ctx), resolveWaitSuffix(wantVersion), ctx.Err())
		}
		return err
	}
	return nil
}

func resolveWaitSuffix(wantVersion string) string {
	if wantVersion == "" {
		return ""
	}
	return fmt.Sprintf(" to %q", wantVersion)
}

// WaitForResolved waits by name when the caller does not have a write result.
func WaitForResolved(ctx context.Context, cl versioned.Interface, namespace, name, wantVersion string, timeout time.Duration) error {
	return pollAlias(ctx, cl, namespace, name, wantVersion, timeout, nil)
}

// WaitForWrittenAlias binds the wait to the server response from create,
// update or rollback. A replacement cannot confirm the caller's write.
func WaitForWrittenAlias(ctx context.Context, cl versioned.Interface, written *fv1.FunctionAlias, timeout time.Duration) error {
	return pollAlias(ctx, cl, written.Namespace, written.Name, written.Spec.Version, timeout, written)
}

func pollAlias(ctx context.Context, cl versioned.Interface, namespace, name, wantVersion string, timeout time.Duration, written *fv1.FunctionAlias) error {
	if timeout <= 0 {
		timeout = util.DefaultWaitTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	get := func(ctx context.Context) (*fv1.FunctionAlias, error) {
		cur, err := cl.CoreV1().FunctionAliases(namespace).Get(ctx, name, metav1.GetOptions{})
		if written != nil {
			if kerrors.IsNotFound(err) {
				return nil, fmt.Errorf("function alias %q was deleted", name)
			}
			if err == nil {
				err = checkTarget(written, cur)
			}
		}
		return cur, err
	}
	return waitForResolved(ctx, get, wantVersion, time.Second)
}
