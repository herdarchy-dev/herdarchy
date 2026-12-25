{{- /* Root-relative links leave the site's base path in raw Markdown, so make them absolute outside code blocks. */ -}}
# {{ .Title }}
{{ $fenced := false }}
{{- range split (strings.TrimSpace .RawContent) "\n" }}
{{- if hasPrefix (strings.TrimSpace .) "```" }}{{ $fenced = not $fenced }}{{ end }}
{{ if $fenced }}{{ . }}{{ else }}{{ replace . "](/" (printf "](%s" site.BaseURL) }}{{ end }}
{{- end -}}
