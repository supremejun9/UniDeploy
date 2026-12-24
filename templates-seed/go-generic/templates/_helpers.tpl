{{/* 资源名：优先应用 values 的 app.name。
ArgoCD 的 helm release name 默认是 Application 名（<app>-<env>），
不能直接用作资源名，否则首次同步会新建而非接管现有工作负载。 */}}
{{- define "unideploy.fullname" -}}
{{- .Values.app.name | default .Release.Name -}}
{{- end -}}

{{/* 顶层镜像引用（入参为渲染根上下文）：
tag 为空（digest 形态 repo@sha256:...）时不追加 :tag */}}
{{- define "unideploy.image" -}}
{{- if .Values.image.tag -}}
{{- printf "%s:%s" .Values.image.repository .Values.image.tag -}}
{{- else -}}
{{- .Values.image.repository -}}
{{- end -}}
{{- end -}}

{{/* 单个容器渲染片段（containers 与 initContainers 共用）。
入参 dict：c = 容器对象，root = 渲染根上下文。
容器自带 image（多容器各用各的）优先，回退顶层 image 拼装。 */}}
{{- define "unideploy.container" -}}
{{- $c := .c -}}
{{- $root := .root -}}
- name: {{ $c.name }}
  image: {{ $c.image | default (include "unideploy.image" $root) | quote }}
  {{- /* 容器显式 imagePullPolicy 优先（反推已含自身镜像推导值），回退顶层默认 */}}
  {{- with $c.imagePullPolicy }}
  imagePullPolicy: {{ . }}
  {{- else with $root.Values.image.pullPolicy }}
  imagePullPolicy: {{ . }}
  {{- end }}
  {{- with $c.command }}
  command:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.args }}
  args:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.workingDir }}
  workingDir: {{ $c.workingDir | quote }}
  {{- end }}
  {{- with $c.ports }}
  ports:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.env }}
  env:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.envFrom }}
  envFrom:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.securityContext }}
  securityContext:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.resources }}
  resources:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.volumeMounts }}
  volumeMounts:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.volumeDevices }}
  volumeDevices:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.startupProbe }}
  startupProbe:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.readinessProbe }}
  readinessProbe:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.livenessProbe }}
  livenessProbe:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $c.lifecycle }}
  lifecycle:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- if $c.stdin }}
  stdin: true
  {{- end }}
  {{- if $c.stdinOnce }}
  stdinOnce: true
  {{- end }}
  {{- if $c.tty }}
  tty: true
  {{- end }}
  {{- with $c.terminationMessagePath }}
  terminationMessagePath: {{ . | quote }}
  {{- end }}
  {{- with $c.terminationMessagePolicy }}
  terminationMessagePolicy: {{ . }}
  {{- end }}
  {{- with $c.restartPolicy }}
  restartPolicy: {{ . }}
  {{- end }}
  {{- with $c.resizePolicy }}
  resizePolicy:
    {{- toYaml . | nindent 4 }}
  {{- end }}
{{- end -}}
