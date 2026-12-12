// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package helm

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
)

const webhookSecretName = "fission-webhook-certs"

func webhookSecret(t *testing.T, docs manifests) *corev1.Secret {
	t.Helper()
	s := decodeAs[corev1.Secret](t, docs.find("Secret", webhookSecretName))
	pair, err := tls.X509KeyPair(s.Data["tls.crt"], s.Data["tls.key"])
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	require.NoError(t, err)
	validators := decodeAs[admissionv1.ValidatingWebhookConfiguration](t, docs.find("ValidatingWebhookConfiguration", "fission-validating-webhooks"))
	mutators := decodeAs[admissionv1.MutatingWebhookConfiguration](t, docs.find("MutatingWebhookConfiguration", "fission-mutating-webhooks"))
	check := func(c admissionv1.WebhookClientConfig) {
		t.Helper()
		roots := x509.NewCertPool()
		require.True(t, roots.AppendCertsFromPEM(c.CABundle))
		require.NotNil(t, c.Service)
		_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: c.Service.Name + "." + c.Service.Namespace + ".svc"})
		require.NoError(t, err)
	}
	require.NotEmpty(t, validators.Webhooks)
	require.NotEmpty(t, mutators.Webhooks)
	for _, w := range validators.Webhooks {
		check(w.ClientConfig)
	}
	for _, w := range mutators.Webhooks {
		check(w.ClientConfig)
	}
	return s
}

// Simulate only the Secret lookup. helm template cannot read cluster state.
// All other code, including both admission configurations, comes from the chart.
func webhookUpgrade(t *testing.T, prior *corev1.Secret, args ...string) *corev1.Secret {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS("../../charts/fission-all")))
	path := filepath.Join(dir, "templates", "_certs.tpl")
	src, err := os.ReadFile(path)
	require.NoError(t, err)
	lookup := []byte(`lookup "v1" "Secret" .Release.Namespace "fission-webhook-certs"`)
	require.Equal(t, 1, bytes.Count(src, lookup))
	src = bytes.Replace(src, lookup, []byte(`(.Files.Get "prior.json" | fromJson)`), 1)
	require.NoError(t, os.WriteFile(path, src, 0600))
	data, err := json.Marshal(prior)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "prior.json"), data, 0600))
	cmd := exec.CommandContext(t.Context(), "helm", append([]string{"template", "fission", dir, "--namespace", "fission", "--is-upgrade"}, args...)...)
	out, err := cmd.Output()
	require.NoError(t, err)
	return webhookSecret(t, parseManifests(t, string(out)))
}

func TestWebhookCertificateUpgrade(t *testing.T) {
	t.Parallel()
	s := webhookSecret(t, render(t))
	require.NotNil(t, s.Annotations, "generated certificate must record renewal metadata")
	s.Annotations["meta.helm.sh/release-name"] = "fission"
	s.Annotations["meta.helm.sh/release-namespace"] = "fission"
	expiry, err := time.Parse(time.RFC3339, s.Annotations["fission.io/cert-not-after"])
	require.NoError(t, err)
	pair, err := tls.X509KeyPair(s.Data["tls.crt"], s.Data["tls.key"])
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	require.NoError(t, err)
	assert.WithinDuration(t, leaf.NotAfter, expiry, time.Minute)
	assert.False(t, expiry.After(leaf.NotAfter))
	assert.Equal(t, "webhook-service.fission.svc,webhook-service.fission.svc.cluster.local", s.Annotations["fission.io/cert-sans"])
	for _, tc := range []struct {
		name   string
		change func(*corev1.Secret)
		flag   string
		reuse  bool
	}{
		{"unchanged", nil, "", true},
		{"legacy", func(s *corev1.Secret) { delete(s.Annotations, "fission.io/cert-not-after") }, "", false},
		{"renew", func(s *corev1.Secret) {
			s.Annotations["fission.io/cert-not-after"] = time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
		}, "", false},
		{"invalid date", func(s *corev1.Secret) { s.Annotations["fission.io/cert-not-after"] = "unknown" }, "", false},
		{"missing key", func(s *corev1.Secret) { delete(s.Data, "tls.key") }, "", false},
		{"changed data", func(s *corev1.Secret) { s.Data["tls.crt"] = s.Data["ca.crt"] }, "", false},
		{"other release", func(s *corev1.Secret) { s.Annotations["meta.helm.sh/release-name"] = "other" }, "", false},
		{"new SAN", nil, "clusterDomain=example.org", false},
		{"explicit rotation", nil, "webhook.regenerateCerts=true", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old := s.DeepCopy()
			if tc.change != nil {
				tc.change(old)
			}
			var args []string
			if tc.flag != "" {
				args = []string{"--set", tc.flag}
			}
			next := webhookUpgrade(t, old, args...)
			for _, k := range []string{"ca.crt", "tls.crt", "tls.key"} {
				assert.Equal(t, tc.reuse, bytes.Equal(s.Data[k], next.Data[k]), "reuse of %s", k)
			}
		})
	}
}

func TestWebhookCertificateSources(t *testing.T) {
	t.Parallel()
	t.Run("cert-manager", func(t *testing.T) {
		t.Parallel()
		docs := render(t, "--set", "webhook.certManager.enabled=true,clusterDomain=example.org")
		assert.Nil(t, docs.find("Secret", webhookSecretName))
		cert := docs.find("Certificate", "fission-webhook-cert")
		require.NotNil(t, cert)
		assert.Contains(t, string(cert.raw), "webhook-service.fission.svc.example.org")
		validators := decodeAs[admissionv1.ValidatingWebhookConfiguration](t, docs.find("ValidatingWebhookConfiguration", "fission-validating-webhooks"))
		mutators := decodeAs[admissionv1.MutatingWebhookConfiguration](t, docs.find("MutatingWebhookConfiguration", "fission-mutating-webhooks"))
		for _, a := range []map[string]string{validators.Annotations, mutators.Annotations} {
			assert.Equal(t, "fission/fission-webhook-cert", a["cert-manager.io/inject-ca-from"])
		}
	})
	t.Run("supplied pair", func(t *testing.T) {
		t.Parallel()
		s := webhookSecret(t, render(t))
		dir := t.TempDir()
		args := []string{"--set", "webhook.regenerateCerts=true"}
		for _, pair := range [][2]string{{"tls.crt", "crtPEM"}, {"tls.key", "keyPEM"}, {"ca.crt", "caBundlePEM"}} {
			path := filepath.Join(dir, pair[0])
			require.NoError(t, os.WriteFile(path, s.Data[pair[0]], 0600))
			args = append(args, "--set-file", "webhook."+pair[1]+"="+path)
		}
		custom := webhookSecret(t, render(t, args...))
		assert.Empty(t, custom.Annotations["fission.io/cert-not-after"])
		for k, v := range s.Data {
			assert.True(t, bytes.Equal(bytes.TrimSpace(v), custom.Data[k]), "supplied %s must survive rotation", k)
		}
	})
	t.Run("incomplete pair", func(t *testing.T) {
		t.Parallel()
		_, err := renderErr(t, "--set", "webhook.crtPEM=partial")
		require.ErrorContains(t, err, "webhook.keyPEM is required")
	})
}
