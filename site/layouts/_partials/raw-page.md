{{- /* Root-relative links leave the site's base path in raw Markdown, so make them absolute outside code blocks. */ -}}
# {{ .Title }}
{{ $fenced := false }}
{{- $rawContent := .RawContent -}}
{{- if and .File (eq .File.Path "docs/_index.md") -}}
{{- $rawContent = replace $rawContent "{{< cards cols=\"2\" >}}" "" -}}
{{- $rawContent = replace $rawContent "{{< card link=\"getting-started/\" title=\"Getting Started\" icon=\"play\" subtitle=\"Install the CLI and plugins, create the store, and spawn a first Lead and Worker.\" >}}" "[Getting Started](/docs/getting-started/): Install the CLI and plugins, create the store, and spawn a first Lead and Worker." -}}
{{- $rawContent = replace $rawContent "{{< card link=\"guides/\" title=\"Guides\" icon=\"book-open\" subtitle=\"Use plugins, mail, evidence, handoffs, patrol, and the local store.\" >}}" "[Guides](/docs/guides/): Use plugins, mail, evidence, handoffs, patrol, and the local store." -}}
{{- $rawContent = replace $rawContent "{{< card link=\"architecture/\" title=\"Architecture\" icon=\"cube-transparent\" subtitle=\"Read the design decisions and the internals of mail and the store.\" >}}" "[Architecture](/docs/architecture/): Read the design decisions and the internals of mail and the store." -}}
{{- $rawContent = replace $rawContent "{{< card link=\"reference/\" title=\"Reference\" icon=\"terminal\" subtitle=\"Look up a command and its flags.\" >}}" "[Reference](/docs/reference/): Look up a command and its flags." -}}
{{- $rawContent = replace $rawContent "{{< /cards >}}" "" -}}
{{- end -}}
{{- range split (strings.TrimSpace $rawContent) "\n" }}
{{- if hasPrefix (strings.TrimSpace .) "```" }}{{ $fenced = not $fenced }}{{ end }}
{{ if $fenced }}{{ . }}{{ else }}{{ replace . "](/" (printf "](%s" site.BaseURL) }}{{ end }}
{{- end -}}
