# {{ .Title }}

{{ printf "\n" }}{{- $fenced := false -}}{{- range split (strings.TrimSpace .RawContent) "\n" }}
{{- $line := . -}}
{{- $trimmed := strings.TrimSpace $line -}}
{{- if hasPrefix $trimmed "```" -}}
{{- $fenced = not $fenced -}}
{{- end -}}
{{- if $fenced -}}
{{ printf "%s\n" $line }}
{{- else -}}
{{- $skip := false -}}
{{- if or (hasPrefix $trimmed "{{< cards") (hasPrefix $trimmed "{{< /cards") -}}
{{- $skip = true -}}
{{- else if hasPrefix $trimmed "{{< card" -}}
{{- $attributes := dict "link" "" "title" "" "subtitle" "" -}}
{{- range $name := slice "link" "title" "subtitle" -}}
{{- $matches := findRESubmatch (printf "\\b%s=\"([^\"]*)\"" $name) $line 1 -}}
{{- if $matches -}}
{{- $attributes = merge $attributes (dict $name (index (index $matches 0) 1)) -}}
{{- end -}}
{{- end -}}
{{- $link := index $attributes "link" -}}
{{- $title := index $attributes "title" -}}
{{- $subtitle := index $attributes "subtitle" -}}
{{- if and $link $title -}}
{{- $trimmedLink := strings.TrimPrefix "/" $link -}}
{{- $line = printf "- [%s](/%s)" $title $trimmedLink -}}
{{- if $subtitle -}}
{{- $line = printf "%s: %s" $line $subtitle -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if not $skip -}}
{{- $line = replace $line "](/" (printf "](%s" site.BaseURL) -}}
{{ printf "%s\n" $line }}
{{- end -}}
{{- end -}}
{{- end -}}
