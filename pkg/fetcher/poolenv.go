// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

const PoolEnvAck = `{"envApplied":true}`

// PoolEnvSources travels only on the executor's signed specialization POST.
type PoolEnvSources struct {
	Env     []core.EnvVar
	EnvFrom []core.EnvFromSource
}

// Keep resolved values out of FunctionLoadRequest, which can appear in pod args.
type runtimeEnvRequest struct {
	FilePath     string            `json:"filepath"`
	FunctionName string            `json:"functionName"`
	EnvVars      map[string]string `json:"envVars"`
}

func checkEnvAck(resp *http.Response) (int, error) {
	defer resp.Body.Close()
	// Do not read an upgraded connection or an error response. A runtime
	// can echo the sensitive values we just sent it.
	if resp.StatusCode != http.StatusOK {
		return http.StatusBadGateway, errors.New("runtime did not acknowledge environment injection")
	}
	var ack struct {
		Applied bool `json:"envApplied"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1025))
	if err != nil || len(data) > 1024 || json.Unmarshal(data, &ack) != nil || !ack.Applied {
		// An untrusted runtime can echo its request. Never propagate the response.
		return http.StatusBadGateway, errors.New("runtime did not acknowledge environment injection")
	}
	return http.StatusOK, nil
}

type envObject struct {
	secret bool
	name   string
}

func (f *Fetcher) resolvePoolEnv(ctx context.Context, load FunctionLoadRequest, s *PoolEnvSources) (map[string]string, error) {
	if load.EnvVersion < 2 || load.FunctionMetadata == nil || load.FunctionMetadata.Namespace == "" || len(s.Env)+len(s.EnvFrom) == 0 {
		return nil, errors.New("invalid PoolMgr environment request")
	}
	ns := load.FunctionMetadata.Namespace
	// Read each object once so multiple keys use the same resource version.
	cache := map[envObject]map[string]string{}
	read := func(obj envObject, optional *bool) (map[string]string, error) {
		if obj.name == "" {
			return nil, errors.New("missing environment source name")
		}
		if data, ok := cache[obj]; ok {
			return data, nil
		}
		var data map[string]string
		var err error
		if obj.secret {
			if obj.name == fv1.InternalAuthSecretName() || obj.name == fv1.TenantAuthKeysSecret || obj.name == fv1.DefaultInternalAuthSecret {
				return nil, errors.New("platform credential reference refused")
			}
			var secret *core.Secret
			secret, err = f.kubeClient.CoreV1().Secrets(ns).Get(ctx, obj.name, metav1.GetOptions{})
			if err == nil {
				data = make(map[string]string, len(secret.Data))
				for k, v := range secret.Data {
					data[k] = string(v)
				}
			}
		} else {
			var cm *core.ConfigMap
			cm, err = f.kubeClient.CoreV1().ConfigMaps(ns).Get(ctx, obj.name, metav1.GetOptions{})
			if err == nil {
				data = cm.Data
			}
		}
		if err != nil {
			if apierrors.IsNotFound(err) && optional != nil && *optional {
				return nil, nil
			}
			return nil, errors.New("cannot read required environment source")
		}
		cache[obj] = data
		return data, nil
	}
	out := map[string]string{}
	set := func(name, value string) error {
		if name == "" || strings.ContainsAny(name, "=\x00") || fv1.IsReservedEnvName(name) || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return errors.New("invalid or reserved environment variable")
		}
		out[name] = value
		return nil
	}
	for _, src := range s.EnvFrom {
		var obj envObject
		var opt *bool
		switch {
		case src.SecretRef != nil && src.ConfigMapRef == nil:
			obj = envObject{true, src.SecretRef.Name}
			opt = src.SecretRef.Optional
		case src.ConfigMapRef != nil && src.SecretRef == nil:
			obj = envObject{false, src.ConfigMapRef.Name}
			opt = src.ConfigMapRef.Optional
		default:
			return nil, errors.New("invalid envFrom source")
		}
		data, err := read(obj, opt)
		if err != nil {
			return nil, err
		}
		for k, v := range data {
			if err := set(src.Prefix+k, v); err != nil {
				return nil, err
			}
		}
	}
	for _, e := range s.Env {
		value := e.Value
		if src := e.ValueFrom; src != nil {
			if value != "" || src.FieldRef != nil || src.ResourceFieldRef != nil {
				return nil, errors.New("invalid environment reference")
			}
			var obj envObject
			var key string
			var opt *bool
			switch {
			case src.SecretKeyRef != nil && src.ConfigMapKeyRef == nil:
				ref := src.SecretKeyRef
				obj = envObject{true, ref.Name}
				key, opt = ref.Key, ref.Optional
			case src.ConfigMapKeyRef != nil && src.SecretKeyRef == nil:
				ref := src.ConfigMapKeyRef
				obj = envObject{false, ref.Name}
				key, opt = ref.Key, ref.Optional
			default:
				return nil, errors.New("invalid environment source")
			}
			data, err := read(obj, opt)
			if err != nil {
				return nil, err
			}
			var ok bool
			value, ok = data[key]
			if !ok {
				if opt != nil && *opt {
					continue
				}
				return nil, errors.New("missing required environment key")
			}
		}
		if err := set(e.Name, value); err != nil {
			return nil, err
		}
	}
	return out, nil
}
