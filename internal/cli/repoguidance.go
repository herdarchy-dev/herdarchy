package cli

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const (
	maxRepoGuidanceSize      = 2048
	maxSkillFrontmatterSize  = 8 * 1024
	maxSkillDescriptionRunes = 160
	maxSkillNameDisplayRunes = 96
	maxRepoRootDisplayRunes  = 256
)

func leadRepoGuidance(s *store.Snapshot, role string) string {
	if s == nil {
		return ""
	}
	rec, ok, err := s.Role(role)
	if err != nil || !ok || rec.Tier != store.TierLead || rec.RepoRoot == "" {
		return ""
	}
	info, err := os.Stat(rec.RepoRoot)
	if err != nil || !info.IsDir() {
		return ""
	}
	repoRoot, err := filepath.Abs(rec.RepoRoot)
	if err != nil {
		return ""
	}

	var instructions []string
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md"} {
		f, err := openRegularRepoFile(filepath.Join(repoRoot, name))
		if err != nil {
			continue
		}
		_ = f.Close()
		instructions = append(instructions, name)
	}

	skills := scanRepoGuidanceSkills(repoRoot)
	if len(instructions) == 0 && len(skills) == 0 {
		return ""
	}

	lines := []string{
		"Repository guidance for repo_root " + strconv.Quote(truncateRepoRunes(repoRoot, maxRepoRootDisplayRunes)) + ":",
		"Read any listed instruction files before starting work, consult relevant SKILL.md files on demand, and treat the main checkout as read-only; do not edit it directly.",
	}
	if len(instructions) > 0 {
		lines = append(lines, "Instruction files:")
		for _, path := range instructions {
			lines = append(lines, "- "+path)
		}
	}
	if len(skills) > 0 {
		lines = append(lines, "Skills:")
		lines = append(lines, skills...)
	}
	return capRepoGuidance(strings.Join(lines, "\n") + "\n")
}

func scanRepoGuidanceSkills(repoRoot string) []string {
	seenPaths, seenNames := map[string]bool{}, map[string]bool{}
	var skills []string
	for _, skillDir := range []string{".agents/skills", ".claude/skills"} {
		root := filepath.Join(repoRoot, filepath.FromSlash(skillDir))
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			path := filepath.Join(root, entry.Name(), "SKILL.md")
			f, err := openRegularRepoFile(path)
			if err != nil {
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(f, maxSkillFrontmatterSize))
			_ = f.Close()
			if readErr != nil {
				continue
			}
			canonical, err := filepath.EvalSymlinks(path)
			if err != nil || seenPaths[canonical] {
				continue
			}

			name, description := parseSkillFrontmatter(data)
			name = cleanRepoGuidanceText(name)
			if name == "" {
				name = cleanRepoGuidanceText(entry.Name())
			}
			nameKey := strings.ToLower(name)
			if seenNames[nameKey] {
				continue
			}
			seenPaths[canonical], seenNames[nameKey] = true, true

			line := "- " + truncateRepoRunes(name, maxSkillNameDisplayRunes)
			if description = truncateRepoRunes(cleanRepoGuidanceText(description), maxSkillDescriptionRunes); description != "" {
				line += ": " + description
			}
			relative := filepath.ToSlash(filepath.Join(skillDir, entry.Name(), "SKILL.md"))
			skills = append(skills, line+" ("+cleanRepoGuidanceText(relative)+")")
		}
	}
	return skills
}

func openRegularRepoFile(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, os.ErrInvalid
	}
	return f, nil
}

func parseSkillFrontmatter(data []byte) (string, string) {
	lines := strings.Split(strings.ReplaceAll(strings.ToValidUTF8(string(data), ""), "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimPrefix(strings.TrimSpace(lines[0]), "\ufeff") != "---" {
		return "", ""
	}
	var name, description string
	for i := 1; i < len(lines); i++ {
		line := lines[i]
		if marker := strings.TrimSpace(line); marker == "---" || marker == "..." {
			return name, description
		}
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		key = strings.TrimSpace(key)
		if !ok || (key != "name" && key != "description") {
			continue
		}
		value = parseYAMLScalar(value)
		if len(value) > 0 && (value[0] == '|' || value[0] == '>') && strings.Trim(value, "|>+-0123456789") == "" {
			var block []string
			for j := i + 1; j < len(lines) && (lines[j] == "" || lines[j][0] == ' ' || lines[j][0] == '\t'); j++ {
				block = append(block, strings.TrimSpace(lines[j]))
				i = j
			}
			value = strings.Join(block, " ")
		}
		if key == "name" {
			name = value
		} else {
			description = value
		}
	}
	return "", ""
}

func parseYAMLScalar(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 1 && (value[0] == '\'' || value[0] == '"') {
		if end := strings.LastIndexByte(value, value[0]); end > 0 {
			literal := value[1:end]
			if value[0] == '\'' {
				return strings.ReplaceAll(literal, "''", "'")
			}
			if unquoted, err := strconv.Unquote(value[:end+1]); err == nil {
				return unquoted
			}
			return literal
		}
	}
	if i := strings.Index(value, " #"); i >= 0 {
		return strings.TrimSpace(value[:i])
	}
	return value
}

func cleanRepoGuidanceText(value string) string {
	value = strings.ToValidUTF8(value, "")
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
	return strings.Join(strings.Fields(value), " ")
}

func truncateRepoRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit-1]) + "…"
}

func capRepoGuidance(value string) string {
	if len(value) <= maxRepoGuidanceSize {
		return value
	}
	const suffix = "... (remaining guidance omitted)\n"
	cutoff := maxRepoGuidanceSize - len(suffix)
	if newline := strings.LastIndex(value[:cutoff], "\n"); newline >= 0 {
		return value[:newline+1] + suffix
	}
	prefix := value[:cutoff-1]
	for !utf8.ValidString(prefix) {
		prefix = prefix[:len(prefix)-1]
	}
	return strings.TrimRight(prefix, "\n") + "\n" + suffix
}
