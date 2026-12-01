package terminal

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func newHTTPManager(t *testing.T) *Manager {
	t.Helper()
	t.Setenv("SHELL", "/bin/sh")
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	manager, err := Open(t.Context(), db)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		manager.Close()
		_ = db.Close()
	})
	return manager
}

func sessionMux(manager *Manager) http.Handler {
	mux := http.NewServeMux()
	manager.Register(mux, func(next http.Handler) http.Handler { return next })
	return mux
}

func postSession(t *testing.T, mux http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/terminal/sessions", strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	return recorder
}

func TestCreateSessionWithCwd(t *testing.T) {
	manager := newHTTPManager(t)
	dir := t.TempDir()
	recorder := postSession(t, sessionMux(manager), `{"cwd": `+strconv.Quote(dir)+`}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	var summary Summary
	if err := json.Unmarshal(recorder.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	session := manager.session(summary.ID)
	if session == nil {
		t.Fatal("session was not registered")
	}
	if session.cmd.Dir != dir {
		t.Fatalf("session cwd = %q, want %q", session.cmd.Dir, dir)
	}
}

func TestCreateSessionWithoutCwd(t *testing.T) {
	manager := newHTTPManager(t)
	mux := sessionMux(manager)
	home, _ := os.UserHomeDir()
	for _, body := range []string{"{}", ""} {
		recorder := postSession(t, mux, body)
		if recorder.Code != http.StatusCreated {
			t.Fatalf("body %q: status = %d: %s", body, recorder.Code, recorder.Body)
		}
		var summary Summary
		if err := json.Unmarshal(recorder.Body.Bytes(), &summary); err != nil {
			t.Fatal(err)
		}
		session := manager.session(summary.ID)
		if session == nil {
			t.Fatal("session was not registered")
		}
		if info, err := os.Stat(home); err == nil && info.IsDir() && session.cmd.Dir != home {
			t.Fatalf("body %q: cwd = %q, want home %q", body, session.cmd.Dir, home)
		}
	}
}

func TestCreateSessionCwdErrors(t *testing.T) {
	manager := newHTTPManager(t)
	mux := sessionMux(manager)
	file := filepath.Join(t.TempDir(), "plain.txt")
	if err := os.WriteFile(file, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	tests := []struct {
		name   string
		cwd    string
		status int
		code   string
	}{
		{"missing", missing, http.StatusNotFound, "cwd_not_found"},
		{"file", file, http.StatusBadRequest, "cwd_not_directory"},
		{"relative", "relative/path", http.StatusBadRequest, "invalid_cwd"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := postSession(t, mux, `{"cwd": `+strconv.Quote(test.cwd)+`}`)
			if recorder.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", recorder.Code, test.status, recorder.Body)
			}
			var failure struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil {
				t.Fatal(err)
			}
			if failure.Code != test.code || failure.Message == "" {
				t.Fatalf("failure = %+v, want code %q", failure, test.code)
			}
		})
	}
	if len(manager.list()) != 0 {
		t.Fatal("rejected cwd started a session")
	}
}

func TestCreateSessionCwdSearchPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory search permission checks")
	}
	manager := newHTTPManager(t)
	mux := sessionMux(manager)
	root := t.TempDir()

	searchOnly := filepath.Join(root, "search-only")
	if err := os.Mkdir(searchOnly, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(searchOnly, 0111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(searchOnly, 0700) })
	recorder := postSession(t, mux, `{"cwd": `+strconv.Quote(searchOnly)+`}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("searchable directory status = %d, want %d: %s", recorder.Code, http.StatusCreated, recorder.Body)
	}

	readOnly := filepath.Join(root, "read-only")
	if err := os.Mkdir(readOnly, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(readOnly, 0444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0700) })
	recorder = postSession(t, mux, `{"cwd": `+strconv.Quote(readOnly)+`}`)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("non-searchable directory status = %d, want %d: %s", recorder.Code, http.StatusForbidden, recorder.Body)
	}
	var failure struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if failure.Code != "cwd_permission_denied" || failure.Message == "" {
		t.Fatalf("failure = %+v", failure)
	}
}

func TestStartMapsCwdPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory search permission checks")
	}
	manager := newHTTPManager(t)
	dir := filepath.Join(t.TempDir(), "read-only")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if _, err := manager.start(Settings{}, dir); !errors.Is(err, errCwdPermission) {
		t.Fatalf("start error = %v, want errCwdPermission", err)
	}
}

func TestStartDefaultSessionDoesNotMapShellPermission(t *testing.T) {
	manager := newHTTPManager(t)
	shell := filepath.Join(t.TempDir(), "shell")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", shell)
	_, err := manager.start(Settings{}, "")
	if err == nil {
		t.Fatal("start succeeded with a non-executable shell")
	}
	if errors.Is(err, errCwdPermission) {
		t.Fatalf("start error = %v, want the raw shell permission error", err)
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("start error = %v, want a permission error", err)
	}
}

func TestCreateSessionCwdPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can enter every directory")
	}
	manager := newHTTPManager(t)
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	recorder := postSession(t, sessionMux(manager), `{"cwd": `+strconv.Quote(dir)+`}`)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d: %s", recorder.Code, http.StatusForbidden, recorder.Body)
	}
	var failure struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if failure.Code != "cwd_permission_denied" {
		t.Fatalf("code = %q", failure.Code)
	}
}

func TestRunSessionExecutesArgumentsAndAcceptsUTF8(t *testing.T) {
	manager := newHTTPManager(t)
	mux := sessionMux(manager)
	dir := t.TempDir()
	const argument = "a b; $HOME"
	body, err := json.Marshal(map[string]any{
		"cwd":     dir,
		"program": "sh",
		"args":    []string{"-c", `stty -echo; printf '<%s>\n' "$1"; read -r line; printf '[%s]\n' "$line"; read -r stop`, "fixture", argument},
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, suffix, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/api/v1/terminal/sessions/"+suffix, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response
	}
	started := call(http.MethodPost, "run", string(body))
	var summary Summary
	if started.Code != http.StatusCreated || json.Unmarshal(started.Body.Bytes(), &summary) != nil || summary.ID == "" {
		t.Fatalf("run: %d %s", started.Code, started.Body)
	}
	session := manager.session(summary.ID)
	if got := session.cmd.Dir; got != dir {
		t.Fatalf("cwd = %q, want %q", got, dir)
	}
	first, initial, reason := session.attach("first", false)
	if reason != 0 || !initial.Controller {
		t.Fatalf("attach: %d %+v", reason, initial)
	}
	if !strings.Contains(initial.Output, "<"+argument+">") {
		readUntil(t, first, "<"+argument+">")
	}
	if err := session.input(t.Context(), first, []byte("中文输入\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, first, "[中文输入]")
	session.detach(first)
	if response := call(http.MethodGet, summary.ID, ""); response.Code != http.StatusOK {
		t.Fatalf("detached session: %d %s", response.Code, response.Body)
	}
	second, resumed, reason := session.attach("second", false)
	if reason != 0 || !resumed.Controller || !strings.Contains(resumed.Output, "[中文输入]") {
		t.Fatalf("reattach: %d %+v", reason, resumed)
	}
	if err := session.input(t.Context(), second, []byte("quit\r")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-second.done:
		if second.reason != closeEnded {
			t.Fatalf("close reason = %d, want %d", second.reason, closeEnded)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("CLI exit did not close the terminal session")
	}
	if response := call(http.MethodGet, summary.ID, ""); response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "session_not_found") {
		t.Fatalf("ended session: %d %s", response.Code, response.Body)
	}
	for _, test := range []struct {
		body   string
		status int
		code   string
	}{
		{`{"program":"relative/path"}`, http.StatusBadRequest, "invalid_program"},
		{`{"program":"/godesk-test-program-does-not-exist"}`, http.StatusUnprocessableEntity, "program_start_failed"},
		{`{"program":"sh","cwd":"relative"}`, http.StatusBadRequest, "invalid_cwd"},
	} {
		response := call(http.MethodPost, "run", test.body)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.code) {
			t.Errorf("run %s: %d %s", test.body, response.Code, response.Body)
		}
	}
}
