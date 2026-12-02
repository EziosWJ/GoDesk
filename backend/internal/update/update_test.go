package update

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplacePreservesOldExecutable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "godesk")
	candidate := filepath.Join(dir, "candidate")
	stagedBackup := filepath.Join(dir, "staged-backup")
	backup := path + ".previous"
	for file, content := range map[string]string{path: "old", candidate: "new"} {
		if err := os.WriteFile(file, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(path, 0o751); err != nil {
		t.Fatal(err)
	}
	current, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := replace(path, candidate, stagedBackup, backup, current); err == nil {
		t.Fatal("expected failure when the backup destination is a directory")
	}
	requireContents(t, path, "old")
	if err := os.Remove(backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(stagedBackup); err != nil {
		t.Fatal(err)
	}
	if err := replace(path, candidate, stagedBackup, backup, current); err != nil {
		t.Fatal(err)
	}
	requireContents(t, path, "new")
	requireContents(t, backup, "old")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o751 {
		t.Errorf("installed mode = %o, want 751", info.Mode().Perm())
	}
}

func requireContents(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("%s = %q, want %q", path, got, want)
	}
}

func TestFinishRestartConfirmsPIDAndFullBuild(t *testing.T) {
	const wantBuild = "godesk v0.2 (abcdef1, 2026-12-01T00:00:00Z)"
	const wantPID = 12
	for _, test := range []struct {
		name   string
		result restartResult
		want   string
	}{
		{"ready", restartResult{PID: wantPID, Build: wantBuild}, ""},
		{"wrong PID", restartResult{PID: 13, Build: wantBuild}, "期望"},
		{"wrong commit", restartResult{PID: wantPID, Build: strings.Replace(wantBuild, "abcdef1", "abcdef2", 1)}, "期望"},
		{"unhealthy", restartResult{Error: "main SQLite unavailable"}, "main SQLite unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			addr := &net.UnixAddr{Name: instanceAddress(t.TempDir(), os.Getpid()), Net: "unix"}
			listener, err := net.ListenUnix("unix", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			client, err := net.DialUnix("unix", nil, addr)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			server, err := listener.AcceptUnix()
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			done := make(chan error, 1)
			go func() {
				if err := readSignal(server, replaced); err != nil {
					done <- err
					return
				}
				done <- json.NewEncoder(server).Encode(test.result)
			}()
			err = finishRestart(client, wantPID, wantBuild)
			if serverErr := <-done; serverErr != nil {
				t.Fatal(serverErr)
			}
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Errorf("finishRestart = %v, want %q", err, test.want)
			}
		})
	}
}

func TestCheckHealthRejectsUnavailableDatabase(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("probe requested %s", r.URL.Path)
		}
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	if err := checkHealth(t.Context(), server.Listener.Addr()); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("checkHealth = %v, want HTTP 503", err)
	}
}
