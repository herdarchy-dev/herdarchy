{{- /* Root-relative links leave the site's base path in raw Markdown, so make them absolute outside code blocks. */ -}}

# {{ .Title }}

{{ $fenced := false }}
{{- $rawContent := .RawContent -}}
{{- if and .File (eq .File.Path "docs/_index.md") -}}
{{- $rawContent = replaceRE "[{][{]< cards[^>]*>[}][}]" "" $rawContent -}}
{{- $rawContent = replaceRE "[{][{]< /cards >[}][}]" "" $rawContent -}}
{{- $rawContent = replaceRE "[{][{]< card link=\"([^\"]+)\" title=\"([^\"]+)\" [^>]*subtitle=\"([^\"]+)\" >[}][}]" "- [$2](/docs/$1): $3" $rawContent -}}
{{- end -}}
{{- range split (strings.TrimSpace $rawContent) "\n" }}
{{- if hasPrefix (strings.TrimSpace .) "```" }}{{ $fenced = not $fenced }}{{ end }}
{{ if $fenced }}{{ . }}{{ else }}{{ replace . "](/" (printf "](%s" site.BaseURL) }}{{ end }}
{{- end -}}
