{{- /* Root-relative links leave the site's base path in raw Markdown, so make them absolute. */ -}}
# {{ .Title }}

{{ strings.Replace .RawContent "](/" (printf "](%s" site.BaseURL) }}
