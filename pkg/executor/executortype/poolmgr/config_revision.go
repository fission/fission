// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"

	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/versioning"
)

const configRevisionAnnotation = "fission.io/config-revision"

// Capture metadata before specialization. A concurrent change can make this
// conservative, but a late publication must never bless stale data with a
// newer revision. Only the digest goes on the pod, never names or values.
func configRevision(ctx context.Context, reader client.Reader, ns string, spec *fv1.FunctionSpec) (string, error) {
	if len(spec.Secrets)+len(spec.ConfigMaps)+len(spec.Env)+len(spec.EnvFrom) == 0 {
		return "", nil
	}
	revisions := make(map[string][2]string)
	record := func(kind, name string, obj client.Object) error {
		key := kind + "/" + name
		if _, ok := revisions[key]; ok {
			return nil
		}
		if reader == nil {
			return fmt.Errorf("configuration cache unavailable")
		}
		err := reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, obj)
		if apierrors.IsNotFound(err) {
			// Optional references can be absent when the pod starts.
			revisions[key] = [2]string{}
			return nil
		}
		if err != nil {
			return err
		}
		revisions[key] = [2]string{string(obj.GetUID()), obj.GetResourceVersion()}
		return nil
	}
	secrets := spec.EnvSecretNames()
	for _, ref := range spec.Secrets {
		secrets = append(secrets, ref.Name)
	}
	for _, name := range secrets {
		if err := record("secret", name, &apiv1.Secret{}); err != nil {
			return "", err
		}
	}
	configs := spec.EnvConfigMapNames()
	for _, ref := range spec.ConfigMaps {
		configs = append(configs, ref.Name)
	}
	for _, name := range configs {
		if err := record("configmap", name, &apiv1.ConfigMap{}); err != nil {
			return "", err
		}
	}
	if len(revisions) == 0 {
		return "", nil
	}
	// JSON sorts the map keys. Keep resource versions opaque.
	data, err := json.Marshal(revisions, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// A pod can predate publication of its FunctionVersion and have no version
// label. Match the immutable owner and generation even in that case.
func (gpm *GenericPoolManager) adoptionSpec(ctx context.Context, fn *fv1.Function, generation int64) (*fv1.FunctionSpec, error) {
	if fn.Generation == generation {
		return &fn.Spec, nil
	}
	var versions fv1.FunctionVersionList
	if err := gpm.crClient.List(ctx, &versions, client.InNamespace(fn.Namespace), client.MatchingLabels{fv1.VersionFunctionUIDLabel: string(fn.UID)}); err != nil {
		return nil, err
	}
	for i := range versions.Items {
		v := &versions.Items[i]
		if v.Spec.FunctionGeneration == generation && versioning.OwnedBy(v, fn) {
			return &v.Spec.Snapshot, nil
		}
	}
	return nil, fmt.Errorf("no snapshot for function %s/%s generation %d", fn.Namespace, fn.Name, generation)
}
