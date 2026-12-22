{{/*
Resolve the serving pair once per render. Both webhook configurations must
pin the certificate mounted from this Secret. Keep private data out of Values.
*/}}
{{- define "webhook.prepareTLS" -}}
{{- if not .webhookTLS -}}
  {{- $cfg := .Values.webhook -}}
  {{- $annotations := dict -}}
  {{- $data := dict -}}
  {{- if or $cfg.crtPEM $cfg.keyPEM $cfg.caBundlePEM -}}
    {{- $crt := required "webhook.crtPEM is required for supplied certificates" (trim $cfg.crtPEM) -}}
    {{- $key := required "webhook.keyPEM is required for supplied certificates" (trim $cfg.keyPEM) -}}
    {{- $data = dict "ca.crt" (b64enc (default $crt (trim $cfg.caBundlePEM))) "tls.crt" (b64enc $crt) "tls.key" (b64enc $key) -}}
  {{- else -}}
    {{- $name := printf "%s.%s.svc" (include "fission-webhook.svc" .) .Release.Namespace -}}
    {{- $dns := list $name (printf "%s.%s" $name (trimSuffix "." .Values.clusterDomain)) -}}
    {{- $sans := join "," (sortAlpha $dns) -}}
    {{- $layout := "2006-01-02T15:04:05Z07:00" -}}
    {{- $now := now -}}
    {{- if and .Release.IsUpgrade (not $cfg.regenerateCerts) -}}
      {{- $old := lookup "v1" "Secret" .Release.Namespace "fission-webhook-certs" -}}
      {{- $meta := default dict $old.metadata -}}
      {{- $a := default dict $meta.annotations -}}
      {{- $d := default dict $old.data -}}
      {{- $expiry := toDate $layout (default "" (index $a "fission.io/cert-not-after")) -}}
      {{- if and
          (eq (index $a "meta.helm.sh/release-name") .Release.Name)
          (eq (index $a "meta.helm.sh/release-namespace") .Release.Namespace)
          (eq (index $a "fission.io/cert-sans") $sans)
          (gt (unixEpoch $expiry | int64) (add (unixEpoch $now) 2592000))
          (index $d "ca.crt") (index $d "tls.crt") (index $d "tls.key")
          (eq (index $a "fission.io/cert-checksum") (sha256sum (toJson $d))) -}}
        {{- $data = $d -}}
        {{- $annotations = pick $a "fission.io/cert-not-after" "fission.io/cert-sans" "fission.io/cert-checksum" -}}
      {{- end -}}
    {{- end -}}
    {{- if not $data -}}
      {{- $days := 365 -}}
      {{- $ca := genCA "fission-ca" $days -}}
      {{- $pair := genSignedCert $name nil $dns $days $ca -}}
      {{- $data = dict "ca.crt" (b64enc $ca.Cert) "tls.crt" (b64enc $pair.Cert) "tls.key" (b64enc $pair.Key) -}}
      {{- $until := dateModify (printf "%dh" (mul $days 24)) $now -}}
      {{- $annotations = dict "fission.io/cert-not-after" (dateInZone $layout $until "UTC")
          "fission.io/cert-sans" $sans "fission.io/cert-checksum" (sha256sum (toJson $data)) -}}
    {{- end -}}
  {{- end -}}
  {{- $_ := set . "webhookTLS" (dict "data" $data "annotations" $annotations) -}}
{{- end -}}
{{- end -}}
