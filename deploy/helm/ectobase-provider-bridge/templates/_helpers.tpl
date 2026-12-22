{{/* The image of a component: (list $ "<image>"). */}}
{{- define "bridge.image" -}}
{{- $root := index . 0 -}}
{{ $root.Values.image.registry }}/{{ index . 1 }}:{{ $root.Values.image.tag | default $root.Chart.AppVersion }}
{{- end -}}

{{/* The --allowed-bridges argument. */}}
{{- define "bridge.allowed" -}}
{{- if not .Values.allowedBridges }}{{ fail "allowedBridges is required: the bridges that Machines may be attached to" }}{{ end -}}
{{ printf "--allowed-bridges=%s" (join "," .Values.allowedBridges) | quote }}
{{- end -}}

{{/* Selector labels of a component: (list $ "<component>"). */}}
{{- define "bridge.selectorLabels" -}}
app.kubernetes.io/instance: {{ (index . 0).Release.Name }}
app.kubernetes.io/component: {{ index . 1 }}
{{- end -}}

{{/* Labels of a component: (list $ "<component>"). */}}
{{- define "bridge.labels" -}}
{{- $root := index . 0 -}}
{{ include "bridge.selectorLabels" . }}
app.kubernetes.io/name: {{ $root.Chart.Name }}
app.kubernetes.io/version: {{ $root.Values.image.tag | default $root.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ $root.Release.Service }}
{{- end -}}

{{/* Where a pod may run, from its component's values. */}}
{{- define "bridge.scheduling" -}}
{{- with .nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}
