package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/cobra/doc"

	"github.com/herdarchy-dev/herdarchy/internal/cli"
)

var guides = []string{"design.md", "store.md", "mail.md", "patrol.md", "commands.md"}
var pluginLink = regexp.MustCompile(`\]\(\.\./plugins/([^)]+)\)`)

func main() {
	out, docsDir := "site/content/docs", "docs"
	flag.StringVar(&out, "out", out, "generated content directory")
	flag.StringVar(&docsDir, "docs", docsDir, "source documentation directory")
	flag.Parse()
	if err := generate(out, docsDir); err != nil {
		fmt.Fprintln(os.Stderr, "docgen:", err)
		os.Exit(1)
	}
}

type commandPage struct {
	cmd  *cobra.Command
	dir  string
	file string
}

func generate(out, docsDir string) error {
	ref := filepath.Join(out, "reference")
	for _, dir := range []string{filepath.Join(out, "guides"), filepath.Join(ref, "cli"), filepath.Join(ref, "internal")} {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	root := cli.NewRootCmd()
	var pages []commandPage
	files := map[string]commandPage{}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		cmd.DisableAutoGenTag = true
		dir := "cli"
		if cli.IsInternalCommand(cmd) {
			dir = "internal"
		}
		file := strings.ReplaceAll(cmd.CommandPath(), " ", "_") + ".md"
		page := commandPage{cmd: cmd, dir: dir, file: file}
		pages = append(pages, page)
		files[file] = page
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)

	for i, page := range pages {
		var buf bytes.Buffer
		link := func(target string) string {
			if dest, ok := files[filepath.Base(target)]; ok {
				if dest.dir == page.dir {
					return dest.file
				}
				return "../" + dest.dir + "/" + dest.file
			}
			return target
		}
		if err := doc.GenMarkdownCustom(page.cmd, &buf, link); err != nil {
			return fmt.Errorf("generate %s: %w", page.cmd.CommandPath(), err)
		}
		body := strings.TrimPrefix(buf.String(), "## "+page.cmd.CommandPath()+"\n\n")
		front := fmt.Sprintf("---\ntitle: %s\nlinkTitle: %s\nweight: %d\n---\n\n", strconv.Quote(page.cmd.CommandPath()), strconv.Quote(page.cmd.CommandPath()), i+1)
		path := filepath.Join(ref, page.dir, page.file)
		if err := os.WriteFile(path, []byte(front+body), 0o644); err != nil {
			return err
		}
	}

	for i, name := range guides {
		source, err := os.ReadFile(filepath.Join(docsDir, name))
		if err != nil {
			return err
		}
		first, body, ok := strings.Cut(string(source), "\n")
		if !ok || !strings.HasPrefix(first, "# ") {
			return fmt.Errorf("%s must start with a level-one heading", name)
		}
		title := strings.TrimPrefix(first, "# ")
		body = rewriteLinks(body)
		content := fmt.Sprintf("---\ntitle: %s\nweight: %d\n---\n\n%s", strconv.Quote(title), i+1, body)
		if err := os.WriteFile(filepath.Join(out, "guides", name), []byte(content), 0o644); err != nil {
			return err
		}
	}
	indexes := []struct{ path, title, body string }{
		{filepath.Join(out, "guides", "_index.md"), "Guides", "Project guides and operational references."},
		{filepath.Join(ref, "_index.md"), "Reference", "Browse the [CLI reference](cli/) and [internal reference](internal/)."},
		{filepath.Join(ref, "cli", "_index.md"), "CLI Reference", "Commands intended for direct use."},
		{filepath.Join(ref, "internal", "_index.md"), "Internal Reference", "Commands used by hooks and orchestration."},
	}
	for _, index := range indexes {
		if err := os.WriteFile(index.path, []byte(fmt.Sprintf("---\ntitle: %s\n---\n\n%s\n", strconv.Quote(index.title), index.body)), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func rewriteLinks(body string) string {
	skillURL := "https://github.com/herdarchy-dev/herdarchy/blob/main/plugins/herdarchy/skills/herdarchy/SKILL.md"
	body = strings.ReplaceAll(body, "../skills/herdarchy/SKILL.md", skillURL)
	return pluginLink.ReplaceAllStringFunc(body, func(link string) string {
		target := pluginLink.FindStringSubmatch(link)[1]
		kind := "blob"
		if strings.HasSuffix(target, "/") {
			kind = "tree"
		}
		return "](" + "https://github.com/herdarchy-dev/herdarchy/" + kind + "/main/plugins/" + target + ")"
	})
}
