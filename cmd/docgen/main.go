// Command docgen writes the generated part of the documentation site: the
// guides staged from docs/ and one reference page for each CLI command.
//
// Links between site pages are written as /docs/... paths. The theme's link
// hook resolves them under the site's base path.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/cobra/doc"

	"github.com/herdarchy-dev/herdarchy/internal/cli"
)

const (
	repoURL       = "https://github.com/herdarchy-dev/herdarchy"
	guidesPath    = "/docs/guides/"
	referencePath = "/docs/reference/"
)

// guide is a file of docs/ that is staged as a page of the guides section.
// The weights leave room for the guides that live in site/content.
type guide struct {
	file, linkTitle string
	weight          int
	description     string
}

var guides = []guide{
	{"mail.md", "Mail", 20, "How asks, replies and notes travel between agents, how the hooks deliver them, and how the sweep finds unhandled mail."},
	{"patrol.md", "Patrol", 60, "What patrol checks on local and remote hosts, what each finding means, and how findings reach Meta."},
	{"store.md", "Store", 70, "Set up the local SQLite store and private.toml, and resolve store and configuration errors."},
	{"commands.md", "Commands", 80, "The full command tree on one page, with the behavior of each command group and the exit codes."},
	{"design.md", "Design", 90, "Roles, layers, non-goals and the recorded design decisions behind Herdarchy."},
}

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

func generate(out, docsDir string) error {
	if err := stageGuides(filepath.Join(out, "guides"), docsDir); err != nil {
		return err
	}
	return writeReference(filepath.Join(out, "reference"))
}

func stageGuides(out, docsDir string) error {
	for _, g := range guides {
		source, err := os.ReadFile(filepath.Join(docsDir, g.file))
		if err != nil {
			return err
		}
		first, body, _ := strings.Cut(string(source), "\n")
		title, ok := strings.CutPrefix(first, "# ")
		if !ok {
			return fmt.Errorf("%s must start with a level-one heading", g.file)
		}
		front := frontMatter{title, g.linkTitle, g.description, g.weight}
		if err := writePage(filepath.Join(out, g.file), front, rewriteLinks(body)); err != nil {
			return err
		}
	}
	return nil
}

var relativeLink = regexp.MustCompile(`\]\(([^)\s#:]+)(#[^)\s]*)?\)`)

// rewriteLinks points the relative links of a file in docs/ at the site page
// of a guide, or at the repository on GitHub for anything outside docs/.
func rewriteLinks(body string) string {
	return relativeLink.ReplaceAllStringFunc(body, func(link string) string {
		m := relativeLink.FindStringSubmatch(link)
		target, fragment := m[1], m[2]
		if file, ok := strings.CutPrefix(target, "../"); ok {
			kind := "blob"
			if strings.HasSuffix(file, "/") {
				kind = "tree"
			}
			return fmt.Sprintf("](%s/%s/main/%s%s)", repoURL, kind, file, fragment)
		}
		return fmt.Sprintf("](%s%s/%s)", guidesPath, strings.TrimSuffix(target, ".md"), fragment)
	})
}

// writeReference writes one page for each command. A command with subcommands
// becomes a section, so the sidebar nests its subcommands under it.
func writeReference(out string) error {
	if err := os.RemoveAll(out); err != nil {
		return err
	}
	root := cli.NewRootCmd()
	var commands, internal []*cobra.Command
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		commands = append(commands, cmd)
		if cli.IsInternalCommand(cmd) {
			internal = append(internal, cmd)
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)
	overview := overviewTable(root)

	for i, cmd := range commands {
		body, err := commandBody(cmd)
		if err != nil {
			return fmt.Errorf("generate %s: %w", cmd.CommandPath(), err)
		}
		front := frontMatter{cmd.CommandPath(), linkTitle(cmd), cmd.Short, i + 1}
		if cmd == root {
			front = frontMatter{"CLI Reference", "CLI", "Every herdarchy command that you or an agent runs directly, with its flags.", 1}
			body = "Commands that you or an agent runs directly. For behavior that spans several commands, see the [Commands guide](/docs/guides/commands/).\n\n" +
				overview + "\n" + body
		}
		if err := writePage(filepath.Join(out, commandFile(cmd)), front, body); err != nil {
			return err
		}
	}

	if err := writePage(filepath.Join(out, "internal", "_index.md"),
		frontMatter{"Internal Reference", "Internal", "Commands that agent hooks, Herdr events and the SSH relay run.", 2},
		"Agent hooks, Herdr events and the SSH relay run these commands. You need them only to write or debug a hook; see [Plugins and Hooks](/docs/guides/plugins-and-hooks/).\n\n"+
			commandTable(internal)); err != nil {
		return err
	}
	return writePage(filepath.Join(out, "_index.md"),
		frontMatter{"Reference", "", "Generated reference for every herdarchy command.", 3},
		"These pages are generated from the command definitions, so they match `herdarchy COMMAND --help`.\n\n"+
			"| Section | Contents |\n| --- | --- |\n"+
			"| [CLI](/docs/reference/cli/) | Commands that you or an agent runs directly |\n"+
			"| [Internal](/docs/reference/internal/) | Commands that agent hooks, Herdr events and the SSH relay run |\n")
}

// commandDir returns the path of a command's page below the reference
// section. A public command nests by its words, as in cli/mail/send. The
// first internal command on a path sits directly under internal, as in
// internal/mail-hook, and its subcommands nest below it.
func commandDir(cmd *cobra.Command) string {
	if !cmd.HasParent() {
		return "cli"
	}
	parent := cmd.Parent()
	if cli.IsInternalCommand(cmd) && !cli.IsInternalCommand(parent) {
		words := strings.Fields(cmd.CommandPath())[1:]
		return "internal/" + strings.Join(words, "-")
	}
	return path.Join(commandDir(parent), cmd.Name())
}

func commandFile(cmd *cobra.Command) string {
	if cmd.HasSubCommands() {
		return filepath.FromSlash(commandDir(cmd) + "/_index.md")
	}
	return filepath.FromSlash(commandDir(cmd) + ".md")
}

func linkTitle(cmd *cobra.Command) string {
	if cmd.HasParent() && cli.IsInternalCommand(cmd) && !cli.IsInternalCommand(cmd.Parent()) {
		return strings.Join(strings.Fields(cmd.CommandPath())[1:], " ")
	}
	return cmd.Name()
}

// commandBody renders the help of cmd with cobra/doc. It replaces cobra's flat
// SEE ALSO list, promotes the headings below the page title, and keeps the
// layout of the help text.
func commandBody(cmd *cobra.Command) (string, error) {
	children := slices.Clone(cmd.Commands()) // cobra/doc adds a help command.
	cmd.DisableAutoGenTag = true
	var buf bytes.Buffer
	if err := doc.GenMarkdownCustom(cmd, &buf, func(link string) string { return link }); err != nil {
		return "", err
	}
	body, _, _ := strings.Cut(buf.String(), "### SEE ALSO\n")
	body = strings.TrimPrefix(body, "## "+cmd.CommandPath()+"\n\n")
	body = strings.Replace(body, cmd.Long, formatLong(cmd.Long), 1)
	body = strings.ReplaceAll(body, "\n### ", "\n## ")
	if !cmd.HasParent() {
		return strings.TrimPrefix(body, cmd.Short+"\n\n"), nil
	}
	if len(children) > 0 {
		body += "## Subcommands\n\n" + commandTable(children) + "\n"
	}
	return body + "## See also\n\n- " + commandLink(cmd.Parent(), cmd.Parent().CommandPath()) + "\n", nil
}

// formatLong turns terminal help text into Markdown. A paragraph with indented
// lines goes into a code block, since Markdown would join its lines.
func formatLong(long string) string {
	blocks := strings.Split(strings.TrimRight(long, "\n"), "\n\n")
	for i, block := range blocks {
		if strings.HasPrefix(block, "  ") || strings.Contains(block, "\n  ") {
			blocks[i] = "```text\n" + strings.TrimRight(block, "\n") + "\n```"
		}
	}
	return strings.ReplaceAll(strings.Join(blocks, "\n\n"), "\n```\n\n```text\n", "\n\n")
}

func commandLink(cmd *cobra.Command, text string) string {
	return fmt.Sprintf("[`%s`](%s%s/)", text, referencePath, commandDir(cmd))
}

func commandTable(commands []*cobra.Command) string {
	table := "| Command | Description |\n| --- | --- |\n"
	for _, cmd := range commands {
		table += fmt.Sprintf("| %s | %s |\n", commandLink(cmd, cmd.CommandPath()), escapeCell(cmd.Short))
	}
	return table
}

// overviewTable lists the top-level commands with links to their public
// subcommands.
func overviewTable(root *cobra.Command) string {
	table := "| Command | Description | Subcommands |\n| --- | --- | --- |\n"
	for _, cmd := range root.Commands() {
		var links []string
		for _, child := range cmd.Commands() {
			if !cli.IsInternalCommand(child) {
				links = append(links, commandLink(child, child.Name()))
			}
		}
		table += fmt.Sprintf("| %s | %s | %s |\n", commandLink(cmd, cmd.Name()), escapeCell(cmd.Short), strings.Join(links, ", "))
	}
	return table
}

func escapeCell(text string) string { return strings.ReplaceAll(text, "|", `\|`) }

type frontMatter struct {
	title, linkTitle, description string
	weight                        int
}

func writePage(file string, front frontMatter, body string) error {
	var page strings.Builder
	fmt.Fprintf(&page, "---\ntitle: %s\n", strconv.Quote(front.title))
	if front.linkTitle != "" {
		fmt.Fprintf(&page, "linkTitle: %s\n", strconv.Quote(front.linkTitle))
	}
	fmt.Fprintf(&page, "description: %s\nweight: %d\n---\n\n%s\n",
		strconv.Quote(front.description), front.weight, strings.TrimSpace(body))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(page.String()), 0o644)
}
