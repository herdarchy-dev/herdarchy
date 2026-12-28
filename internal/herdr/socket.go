package herdr

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"time"
)

const socketTimeout = 5 * time.Second

// ResolveSocketPath uses only the supplied environment lookup.
func ResolveSocketPath(getenv func(string) string) string {
	if getenv == nil {
		return ""
	}
	if path := getenv("HERDR_SOCKET_PATH"); path != "" {
		return path
	}
	if base := getenv("XDG_CONFIG_HOME"); base != "" {
		return filepath.Join(base, "herdr", "herdr.sock")
	}
	if home := getenv("HOME"); home != "" {
		return filepath.Join(home, ".config", "herdr", "herdr.sock")
	}
	return ""
}

// MoveWorkspaceBlock sends workspace IDs to the end of the sidebar order.
func MoveWorkspaceBlock(ctx context.Context, socketPath string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return socketRequest(ctx, socketPath, "workspace.move_block", map[string]any{
		"workspace_ids": ids, "before_workspace_id": nil,
	})
}

// MoveTab moves one tab to an index in its workspace's ordered tab list.
func MoveTab(ctx context.Context, socketPath, tabID string, insertIndex int) error {
	return socketRequest(ctx, socketPath, "tab.move", map[string]any{
		"tab_id": tabID, "insert_index": insertIndex,
	})
}

func socketRequest(ctx context.Context, path, method string, params any) error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return fmt.Errorf("create Herdr request ID: %w", err)
	}
	line, err := json.Marshal(struct {
		ID     string `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params"`
	}{hex.EncodeToString(id[:]), method, params})
	if err != nil {
		return err
	}
	dialer := net.Dialer{Timeout: socketTimeout}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline := time.Now().Add(socketTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return err
	}
	response, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("read Herdr socket response: %w", err)
	}
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(response, &envelope); err != nil {
		return fmt.Errorf("decode Herdr socket response: %w", err)
	}
	if len(envelope.Error) != 0 && string(envelope.Error) != "null" {
		return fmt.Errorf("Herdr socket error: %s", envelope.Error)
	}
	return nil
}
