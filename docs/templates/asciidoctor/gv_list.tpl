{{- define "gvList" -}}
{{- $groupVersions := . -}}

// Generated documentation. Please do not edit.
:anchor_prefix: k8s-api

[id="{p}-api-reference"]
== API Reference

:minio-image: https://github.com/aursu/minio/pkgs/container/minio[DefaultMinIOImage]
:kes-image: https://github.com/aursu/minio-kes/pkgs/container/kes[DefaultKESImage]

{{ range $groupVersions }}
{{ template "gvDetails" . }}
{{ end }}

{{- end -}}
