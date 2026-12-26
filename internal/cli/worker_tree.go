package cli

import (
	"fmt"
	"io"
	"strings"
)

func printRoleTree(w io.Writer, rows []workerListRow) error {
	byRole := map[string]workerListRow{}
	children := map[string][]string{}
	var roots []string
	for _, row := range rows {
		byRole[row.Role] = row
	}
	for _, row := range rows {
		if row.ParentRole == "" || byRole[row.ParentRole].Role == "" {
			roots = append(roots, row.Role)
		} else {
			children[row.ParentRole] = append(children[row.ParentRole], row.Role)
		}
	}
	visited := map[string]bool{}
	var walk func(name string, depth int) error
	walk = func(name string, depth int) error {
		if visited[name] {
			return nil
		}
		visited[name] = true
		row := byRole[name]
		indent := strings.Repeat("  ", depth)
		if _, err := fmt.Fprintf(w, "%s%s (%s, %s, live=%s, asks=%d)\n",
			indent, row.Role, row.Tier, row.State, row.LiveState, row.OpenAsks); err != nil {
			return err
		}
		for _, c := range children[name] {
			if err := walk(c, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, root := range roots {
		if err := walk(root, 0); err != nil {
			return err
		}
	}
	// Print any remaining roles if a corrupted parent link disconnected them from roots.
	for _, row := range rows {
		if !visited[row.Role] {
			if err := walk(row.Role, 0); err != nil {
				return err
			}
		}
	}
	return nil
}
