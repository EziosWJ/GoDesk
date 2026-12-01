package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"godesk/internal/privileges"

	"github.com/coder/websocket"
	"golang.org/x/sys/unix"
)

func (m *Manager) Register(mux *http.ServeMux, requireSession func(http.Handler) http.Handler) {
	routes := map[string]http.HandlerFunc{
		"GET /api/v1/terminal/sessions":              m.listHTTP,
		"POST /api/v1/terminal/sessions":             m.createHTTP,
		"POST /api/v1/terminal/sessions/run":         m.runHTTP,
		"GET /api/v1/terminal/sessions/{id}":         m.getHTTP,
		"PATCH /api/v1/terminal/sessions/{id}":       m.renameHTTP,
		"DELETE /api/v1/terminal/sessions/{id}":      m.endHTTP,
		"GET /api/v1/terminal/sessions/{id}/connect": m.connectHTTP,
		"GET /api/v1/terminal/sudo":                  sudoSetupHTTP,
		"GET /api/v1/settings/terminal":              m.settingsHTTP,
		"PUT /api/v1/settings/terminal":              m.updateSettingsHTTP,
	}
	for pattern, handler := range routes {
		mux.Handle(pattern, requireSession(handler))
	}
}

func sudoSetupHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	status := struct {
		SetupCommand string `json:"setupCommand,omitempty"`
	}{}
	if privileges.Probe(ctx) != nil {
		if ctx.Err() != nil {
			http.Error(w, "sudo status unavailable", http.StatusServiceUnavailable)
			return
		}
		path, err := os.Executable()
		if err != nil {
			failed(w, err)
			return
		}
		quotedPath := "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
		status.SetupCommand = "sudo -u root -- " + quotedPath + " --setup-sudo"
	}
	writeJSON(w, http.StatusOK, status)
}

func (m *Manager) listHTTP(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, m.list())
}

func (m *Manager) createHTTP(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Cwd string `json:"cwd"`
	}
	if !readJSONOptional(w, r, &form) {
		return
	}
	dir, cwdErr := sessionDir(form.Cwd)
	if cwdErr != nil {
		writeRequestError(w, cwdErr)
		return
	}
	settings, err := m.settings(r.Context())
	if err != nil {
		failed(w, err)
		return
	}
	summary, err := m.start(settings, dir)
	if errors.Is(err, errShuttingDown) {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if errors.Is(err, errCwdPermission) {
		writeRequestError(w, &requestError{http.StatusForbidden, "cwd_permission_denied", "没有访问该工作目录的权限"})
		return
	}
	if err != nil {
		failed(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, summary)
}

func (m *Manager) getHTTP(w http.ResponseWriter, r *http.Request) {
	if session := m.session(r.PathValue("id")); session != nil {
		session.mu.Lock()
		ended, summary := session.ended, session.summaryLocked()
		session.mu.Unlock()
		if !ended {
			writeJSON(w, http.StatusOK, summary)
			return
		}
	}
	writeRequestError(w, &requestError{http.StatusNotFound, "session_not_found", "终端会话已不存在"})
}

func (m *Manager) runHTTP(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Cwd     string   `json:"cwd"`
		Program string   `json:"program"`
		Args    []string `json:"args"`
	}
	if !readJSON(w, r, &form) {
		return
	}
	if strings.TrimSpace(form.Program) == "" || strings.ContainsRune(form.Program, 0) ||
		(strings.ContainsRune(form.Program, '/') && !filepath.IsAbs(form.Program)) {
		writeRequestError(w, &requestError{http.StatusBadRequest, "invalid_program", "程序必须是绝对路径或 PATH 中的命令名"})
		return
	}
	for _, arg := range form.Args {
		if strings.ContainsRune(arg, 0) {
			writeRequestError(w, &requestError{http.StatusBadRequest, "invalid_args", "程序参数不能包含空字符"})
			return
		}
	}
	dir, cwdErr := sessionDir(form.Cwd)
	if cwdErr != nil {
		writeRequestError(w, cwdErr)
		return
	}
	settings, err := m.settings(r.Context())
	if err != nil {
		failed(w, err)
		return
	}
	// The process belongs to the terminal session and outlives this HTTP request.
	summary, err := m.startCommand(settings, dir, exec.Command(form.Program, form.Args...))
	switch {
	case err == nil:
		writeJSON(w, http.StatusCreated, summary)
	case errors.Is(err, errShuttingDown):
		writeRequestError(w, &requestError{http.StatusServiceUnavailable, "terminal_unavailable", "终端暂不可用"})
	case errors.Is(err, os.ErrPermission):
		// A failed exec also returns EACCES. Confirm the directory before attributing it.
		if _, cwdErr := sessionDir(form.Cwd); cwdErr != nil {
			writeRequestError(w, cwdErr)
			return
		}
		fallthrough
	default:
		writeRequestError(w, &requestError{http.StatusUnprocessableEntity, "program_start_failed", err.Error()})
	}
}

type requestError struct {
	status  int
	code    string
	message string
}

func writeRequestError(w http.ResponseWriter, failure *requestError) {
	writeJSON(w, failure.status, struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{failure.code, failure.message})
}

// sessionDir validates a requested working directory. The Shell always runs as
// the GoDesk host account, so the check uses the caller's effective credentials
// and requires search (X_OK) permission, which is what chdir needs.
func sessionDir(cwd string) (string, *requestError) {
	if cwd == "" {
		return "", nil
	}
	if !filepath.IsAbs(cwd) {
		return "", &requestError{http.StatusBadRequest, "invalid_cwd", "工作目录必须是绝对路径"}
	}
	dir := filepath.Clean(cwd)
	info, err := os.Stat(dir)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "", &requestError{http.StatusNotFound, "cwd_not_found", "工作目录不存在"}
		case errors.Is(err, fs.ErrPermission):
			return "", &requestError{http.StatusForbidden, "cwd_permission_denied", "没有访问该工作目录的权限"}
		default:
			return "", &requestError{http.StatusBadRequest, "invalid_cwd", "无法访问工作目录"}
		}
	}
	if !info.IsDir() {
		return "", &requestError{http.StatusBadRequest, "cwd_not_directory", "工作目录不是文件夹"}
	}
	if err := unix.Faccessat(unix.AT_FDCWD, dir, unix.X_OK, unix.AT_EACCESS); err != nil {
		switch {
		case errors.Is(err, fs.ErrPermission):
			return "", &requestError{http.StatusForbidden, "cwd_permission_denied", "没有访问该工作目录的权限"}
		case errors.Is(err, fs.ErrNotExist):
			return "", &requestError{http.StatusNotFound, "cwd_not_found", "工作目录不存在"}
		default:
			return "", &requestError{http.StatusBadRequest, "invalid_cwd", "无法进入工作目录"}
		}
	}
	return dir, nil
}

func (m *Manager) renameHTTP(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &form) {
		return
	}
	name := strings.TrimSpace(form.Name)
	if name == "" {
		http.Error(w, "enter a session name", http.StatusBadRequest)
		return
	}
	if session := m.session(r.PathValue("id")); session != nil {
		if summary, ok := session.rename(name); ok {
			writeJSON(w, http.StatusOK, summary)
			return
		}
	}
	http.NotFound(w, r)
}

func (m *Manager) endHTTP(w http.ResponseWriter, r *http.Request) {
	session := m.session(r.PathValue("id"))
	if session == nil || !session.finish(true) {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (m *Manager) settingsHTTP(w http.ResponseWriter, r *http.Request) {
	settings, err := m.settings(r.Context())
	if err != nil {
		failed(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (m *Manager) updateSettingsHTTP(w http.ResponseWriter, r *http.Request) {
	var form struct {
		ScrollbackLines *int32 `json:"scrollbackLines"`
	}
	if !readJSON(w, r, &form) {
		return
	}
	if form.ScrollbackLines == nil || *form.ScrollbackLines < 0 {
		http.Error(w, "provide a non-negative scrollback line count", http.StatusBadRequest)
		return
	}
	settings := Settings{ScrollbackLines: *form.ScrollbackLines}
	if err := m.saveSettings(r.Context(), settings); err != nil {
		failed(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func readJSON(w http.ResponseWriter, r *http.Request, form any) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(form); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return false
	}
	return true
}

// readJSONOptional keeps clients that send an empty body compatible while
// still accepting the usual JSON object.
func readJSONOptional(w http.ResponseWriter, r *http.Request, form any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return false
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
		return false
	}
	if err := json.Unmarshal(body, form); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func failed(w http.ResponseWriter, err error) {
	slog.Error("terminal request failed", "error", err)
	http.Error(w, "terminal unavailable", http.StatusInternalServerError)
}

func (m *Manager) connectHTTP(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()

	session := m.session(r.PathValue("id"))
	if session == nil {
		_ = ws.Close(closeEnded, "session ended")
		return
	}
	query := r.URL.Query()
	conn, initial, rejected := session.attach(query.Get("client"), query.Get("takeover") == "1")
	if rejected != 0 {
		_ = ws.Close(websocket.StatusCode(rejected), "session unavailable")
		return
	}
	defer session.detach(conn)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	ws.SetReadLimit(1 << 20)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		session.readConnection(ctx, ws, conn)
	}()
	initialFrame, err := json.Marshal(initial)
	if err != nil || writeFrame(ctx, ws, websocket.MessageText, initialFrame) != nil {
		return
	}

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-conn.done:
			finishConnection(ctx, ws, conn)
			return
		default:
		}
		select {
		case <-conn.done:
			finishConnection(ctx, ws, conn)
			return
		case <-readerDone:
			// The session can end while a read is in flight.
			// Preserve its close status.
			select {
			case <-conn.done:
				finishConnection(ctx, ws, conn)
			default:
			}
			return
		case frame := <-conn.output:
			if writeTerminalFrame(ctx, ws, frame) != nil {
				return
			}
		case <-ping.C:
			pingCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			err := ws.Ping(pingCtx)
			stop()
			if err != nil {
				return
			}
		}
	}
}

func finishConnection(ctx context.Context, ws *websocket.Conn, conn *connection) {
	if conn.reason == closeEnded {
		// Deliver the final command output before reporting that the Shell ended.
		for len(conn.output) > 0 {
			if writeTerminalFrame(ctx, ws, <-conn.output) != nil {
				return
			}
		}
	}
	_ = ws.Close(websocket.StatusCode(conn.reason), "")
}

func writeTerminalFrame(ctx context.Context, ws *websocket.Conn, frame terminalFrame) error {
	if frame.event == nil {
		return writeFrame(ctx, ws, websocket.MessageBinary, frame.output)
	}
	data, err := json.Marshal(frame.event)
	if err != nil {
		return err
	}
	return writeFrame(ctx, ws, websocket.MessageText, data)
}

func writeFrame(ctx context.Context, ws *websocket.Conn, kind websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return ws.Write(ctx, kind, data)
}

func (s *session) readConnection(ctx context.Context, ws *websocket.Conn, conn *connection) {
	for {
		kind, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		if kind == websocket.MessageBinary {
			if err := s.input(ctx, conn, data); err != nil {
				return
			}
			continue
		}
		var message struct {
			Type string `json:"type"`
			Cols int    `json:"cols"`
			Rows int    `json:"rows"`
		}
		if json.Unmarshal(data, &message) != nil {
			continue
		}
		switch message.Type {
		case "resize":
			s.resize(conn, message.Cols, message.Rows)
		case "takeover":
			s.takeControl(conn)
		}
	}
}
