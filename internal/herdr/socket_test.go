package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"testing"
)

func TestResolveSocketPath(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"HERDR_SOCKET_PATH": "/custom"}, "/custom"},
		{map[string]string{"XDG_CONFIG_HOME": "/cfg", "HOME": "/sandbox"}, "/cfg/herdr/herdr.sock"},
		{map[string]string{"HOME": "/sandbox"}, "/sandbox/.config/herdr/herdr.sock"},
		{nil, ""},
	} {
		got := ResolveSocketPath(func(k string) string { return tc.env[k] })
		if got != tc.want {
			t.Fatalf("ResolveSocketPath = %q, want %q", got, tc.want)
		}
	}
}

func TestMoveWorkspaceBlockSocket(t *testing.T) {
	for _, tc := range []struct {
		response string
		wantErr  bool
	}{{"{}\n", false}, {"{\"error\":{\"code\":\"bad\"}}\n", true}} {
		path := filepath.Join(t.TempDir(), "herdr.sock")
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				done <- err
				return
			}
			defer c.Close()
			var req struct {
				ID, Method string
				Params     map[string]json.RawMessage
			}
			err = json.NewDecoder(bufio.NewReader(c)).Decode(&req)
			if err == nil && (req.ID == "" || req.Method != "workspace.move_block" || string(req.Params["before_workspace_id"]) != "null" || string(req.Params["workspace_ids"]) != `["w2","w1"]`) {
				err = errors.New("unexpected request")
			}
			if err == nil {
				_, err = c.Write([]byte(tc.response))
			}
			done <- err
		}()
		err = MoveWorkspaceBlock(context.Background(), path, []string{"w2", "w1"})
		serverErr := <-done
		_ = l.Close()
		if (err != nil) != tc.wantErr {
			t.Fatalf("MoveWorkspaceBlock error = %v, wantErr %v", err, tc.wantErr)
		}
		if serverErr != nil {
			t.Fatal(serverErr)
		}
	}
}
