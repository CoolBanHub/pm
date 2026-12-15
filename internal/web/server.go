package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CoolBanHub/pm/internal/config"
	"github.com/CoolBanHub/pm/internal/control"
	"github.com/CoolBanHub/pm/internal/supervisor"

	"gopkg.in/yaml.v3"
)

//go:embed static/*
var staticFiles embed.FS

type Backend interface {
	Execute(control.Request) control.Response
	Events(after uint64, limit int) []supervisor.Event
	ConfigPath() string
}

// defaultSessionTTL is how long a login session stays valid; activity slides
// the deadline forward.
const defaultSessionTTL = 24 * time.Hour

// loginFailureDelay slows down credential brute-forcing.
const loginFailureDelay = 500 * time.Millisecond

type Server struct {
	listen     string
	username   string
	password   string
	backend    Backend
	logger     *log.Logger
	http       *http.Server
	configMu   sync.Mutex
	sessionMu  sync.Mutex
	sessions   map[string]time.Time // sha256(token) -> expiry
	sessionTTL time.Duration
}

func NewServer(listen, username, password string, backend Backend, logger *log.Logger) *Server {
	server := &Server{
		listen:     listen,
		username:   username,
		password:   password,
		backend:    backend,
		logger:     logger,
		sessions:   make(map[string]time.Time),
		sessionTTL: defaultSessionTTL,
	}
	server.http = &http.Server{
		Addr:              listen,
		Handler:           server.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	return server
}

func (s *Server) Serve(ctx context.Context) error {
	listener, err := net.Listen("tcp", s.listen)
	if err != nil {
		return fmt.Errorf("listen on web address %s: %w", s.listen, err)
	}
	s.logger.Printf("web administration listening on http://%s", displayAddress(listener.Addr().String()))
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.http.Shutdown(shutdownCtx)
	}()
	if err := s.http.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("POST /api/v1/login", s.public(s.handleLogin))
	mux.HandleFunc("POST /api/v1/logout", s.api(s.handleLogout))
	mux.HandleFunc("GET /api/v1/session", s.public(s.handleSession))
	mux.HandleFunc("GET /api/v1/processes", s.api(s.handleProcesses))
	mux.HandleFunc("GET /api/v1/processes/{name}/config", s.api(s.handleGetProcessConfig))
	mux.HandleFunc("POST /api/v1/processes", s.api(s.handleCreateProcess))
	mux.HandleFunc("PUT /api/v1/processes/{name}", s.api(s.handleUpdateProcess))
	mux.HandleFunc("DELETE /api/v1/processes/{name}", s.api(s.handleDeleteProcess))
	mux.HandleFunc("POST /api/v1/processes/{name}/{action}", s.api(s.handleProcessAction))
	mux.HandleFunc("POST /api/v1/actions/{action}", s.api(s.handleBulkAction))
	mux.HandleFunc("POST /api/v1/groups/{group}/{action}", s.api(s.handleGroupAction))
	mux.HandleFunc("GET /api/v1/events", s.api(s.handleEvents))
	mux.HandleFunc("GET /api/v1/logs/{name}", s.api(s.handleLog))
	mux.HandleFunc("GET /api/v1/logs/{name}/stream", s.api(s.handleLogStream))
	mux.HandleFunc("GET /api/v1/config", s.api(s.handleGetConfig))
	mux.HandleFunc("POST /api/v1/config/validate", s.api(s.handleValidateConfig))
	mux.HandleFunc("PUT /api/v1/config", s.api(s.handlePutConfig))

	assets, index, assetVersion := versionedWebAssets()
	files := http.FileServer(http.FS(assets))
	mux.HandleFunc("GET /assets/{version}/{name}", func(w http.ResponseWriter, r *http.Request) {
		setStaticSecurityHeaders(w)
		if r.PathValue("version") != assetVersion {
			http.NotFound(w, r)
			return
		}
		name := r.PathValue("name")
		if name != "app.js" && name != "app.css" && name != "favicon.svg" {
			http.NotFound(w, r)
			return
		}
		content, err := fs.ReadFile(assets, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(content))
	})
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setStaticSecurityHeaders(w)
		if r.URL.Path == "/" {
			serveWebIndex(w, index)
			return
		}
		if _, err := fs.Stat(assets, strings.TrimPrefix(r.URL.Path, "/")); err != nil {
			serveWebIndex(w, index)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	}))
	return mux
}

func versionedWebAssets() (fs.FS, []byte, string) {
	assets, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(fmt.Sprintf("load embedded web assets: %v", err))
	}
	index, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		panic(fmt.Sprintf("load embedded web index: %v", err))
	}
	hash := sha256.New()
	for _, name := range []string{"app.css", "app.js", "favicon.svg"} {
		content, readErr := fs.ReadFile(assets, name)
		if readErr != nil {
			panic(fmt.Sprintf("load embedded web asset %s: %v", name, readErr))
		}
		_, _ = hash.Write(content)
	}
	version := hex.EncodeToString(hash.Sum(nil))[:12]
	prefix := []byte("/assets/" + version + "/")
	index = bytes.ReplaceAll(index, []byte("/app.css"), append(append([]byte(nil), prefix...), "app.css"...))
	index = bytes.ReplaceAll(index, []byte("/app.js"), append(append([]byte(nil), prefix...), "app.js"...))
	index = bytes.ReplaceAll(index, []byte("/favicon.svg"), append(append([]byte(nil), prefix...), "favicon.svg"...))
	return assets, index, version
}

func setStaticSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:; connect-src 'self'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func serveWebIndex(w http.ResponseWriter, index []byte) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(index)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	response := s.backend.Execute(control.Request{Action: "status"})
	if !response.OK {
		writeError(w, http.StatusServiceUnavailable, response.Message)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// public wraps handlers that must stay reachable without a session (login,
// the session probe) while keeping the same-origin protection for writes.
func (s *Server) public(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
			writeError(w, http.StatusForbidden, "request origin does not match this server")
			return
		}
		next(w, r)
	}
}

func (s *Server) api(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if s.authEnabled() && !s.validSession(r) {
			writeError(w, http.StatusUnauthorized, "invalid session token")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
			writeError(w, http.StatusForbidden, "request origin does not match this server")
			return
		}
		next(w, r)
	}
}

func (s *Server) authEnabled() bool {
	return s.username != "" && s.password != ""
}

// validSession reports whether the request carries a live session token and
// slides its expiry forward on success.
func (s *Server) validSession(r *http.Request) bool {
	provided := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if provided == "" {
		return false
	}
	key := sessionKey(provided)
	now := time.Now()
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	expiry, exists := s.sessions[key]
	if !exists || !now.Before(expiry) {
		if exists {
			delete(s.sessions, key)
		}
		return false
	}
	s.sessions[key] = now.Add(s.sessionTTL)
	return true
}

func sessionKey(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

// credentialsMatch compares both fields in constant time via their SHA-256
// digests so neither lengths nor early mismatches leak through timing.
func (s *Server) credentialsMatch(username, password string) bool {
	userMatch := subtle.ConstantTimeCompare(digest(s.username), digest(username))
	passMatch := subtle.ConstantTimeCompare(digest(s.password), digest(password))
	return userMatch == 1 && passMatch == 1
}

func digest(value string) []byte {
	sum := sha256.Sum256([]byte(value))
	return sum[:]
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.authEnabled() {
		writeError(w, http.StatusConflict, "web authentication is not configured")
		return
	}
	var credentials struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeBody(r, &credentials); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.credentialsMatch(credentials.Username, credentials.Password) {
		time.Sleep(loginFailureDelay)
		writeError(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		writeError(w, http.StatusInternalServerError, "generate session token")
		return
	}
	token := hex.EncodeToString(raw)
	expiresAt := time.Now().Add(s.sessionTTL)
	s.sessionMu.Lock()
	s.pruneSessionsLocked(time.Now())
	s.sessions[sessionKey(token)] = expiresAt
	s.sessionMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "expires_at": expiresAt.UTC().Format(time.RFC3339)})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.authEnabled() {
		provided := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if provided != "" {
			s.sessionMu.Lock()
			delete(s.sessions, sessionKey(provided))
			s.sessionMu.Unlock()
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "logged out"})
}

// pruneSessionsLocked removes expired sessions; s.sessionMu must be held.
func (s *Server) pruneSessionsLocked(now time.Time) {
	for key, expiry := range s.sessions {
		if !now.Before(expiry) {
			delete(s.sessions, key)
		}
	}
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	authenticated := !s.authEnabled() || s.validSession(r)
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": authenticated, "auth_required": s.authEnabled()})
}

func (s *Server) handleProcesses(w http.ResponseWriter, _ *http.Request) {
	response := s.backend.Execute(control.Request{Action: "status"})
	if !response.OK {
		writeError(w, http.StatusInternalServerError, response.Message)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"processes":  response.Processes,
		"host":       response.Host,
		"disk_used":  response.DiskUsed,
		"disk_total": response.DiskTotal,
		"timestamp":  time.Now(),
	})
}

func (s *Server) handleProcessAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if action != "start" && action != "stop" && action != "restart" && action != "reset-restarts" && action != "pause" && action != "resume" {
		writeError(w, http.StatusNotFound, "unknown process action")
		return
	}
	response := s.backend.Execute(control.Request{Action: action, Names: []string{r.PathValue("name")}})
	writeControlResponse(w, response)
}

func (s *Server) handleCreateProcess(w http.ResponseWriter, r *http.Request) {
	program := config.DefaultProgram()
	if err := decodeBody(r, &program); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	err := s.updatePrograms(func(programs []config.Program) ([]config.Program, error) {
		for _, existing := range programs {
			if existing.Name == program.Name {
				return nil, fmt.Errorf("program %q already exists", program.Name)
			}
		}
		return append(programs, program), nil
	})
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"message": "process created", "program": program})
}

func (s *Server) handleGetProcessConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := config.LoadOrDefault(s.backend.ConfigPath())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, program := range cfg.Programs {
		if program.Name == r.PathValue("name") {
			writeJSON(w, http.StatusOK, map[string]any{"program": program})
			return
		}
	}
	writeError(w, http.StatusNotFound, fmt.Sprintf("unknown program %q", r.PathValue("name")))
}

func (s *Server) handleUpdateProcess(w http.ResponseWriter, r *http.Request) {
	program := config.DefaultProgram()
	if err := decodeBody(r, &program); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	originalName := r.PathValue("name")
	err := s.updatePrograms(func(programs []config.Program) ([]config.Program, error) {
		position := -1
		for i, existing := range programs {
			if existing.Name == originalName {
				position = i
			}
			if existing.Name == program.Name && existing.Name != originalName {
				return nil, fmt.Errorf("program %q already exists", program.Name)
			}
		}
		if position < 0 {
			return nil, fmt.Errorf("unknown program %q", originalName)
		}
		programs[position] = program
		return programs, nil
	})
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": "process updated", "program": program})
}

// handleDeleteProcess removes a program from the configuration and reloads.
// The reload stops a still-running process (Manager.Apply stops programs that
// disappear from the config), so deletion works without pausing first.
func (s *Server) handleDeleteProcess(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	status := s.backend.Execute(control.Request{Action: "status", Names: []string{name}})
	if !status.OK || len(status.Processes) != 1 || status.Processes[0].Name != name {
		message := status.Message
		if message == "" {
			message = fmt.Sprintf("unknown program %q", name)
		}
		writeError(w, http.StatusNotFound, message)
		return
	}
	err := s.updatePrograms(func(programs []config.Program) ([]config.Program, error) {
		result := make([]config.Program, 0, len(programs))
		found := false
		for _, program := range programs {
			if program.Name == name {
				found = true
				continue
			}
			result = append(result, program)
		}
		if !found {
			return nil, fmt.Errorf("unknown program %q", name)
		}
		return result, nil
	})
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "process deleted"})
}

func (s *Server) handleBulkAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if action != "start" && action != "stop" && action != "restart" && action != "reset-restarts" && action != "pause" && action != "resume" && action != "reload" {
		writeError(w, http.StatusNotFound, "unknown bulk action")
		return
	}
	names := []string{"all"}
	if action == "reload" {
		names = nil
	} else if r.ContentLength != 0 {
		var request struct {
			Names []string `json:"names"`
		}
		if err := decodeBody(r, &request); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(request.Names) == 0 {
			writeError(w, http.StatusBadRequest, "at least one process must be selected")
			return
		}
		names = request.Names
	}
	response := s.backend.Execute(control.Request{Action: action, Names: names})
	writeControlResponse(w, response)
}

func (s *Server) handleGroupAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if action != "start" && action != "stop" && action != "restart" {
		writeError(w, http.StatusNotFound, "unknown group action")
		return
	}
	status := s.backend.Execute(control.Request{Action: "status"})
	if !status.OK {
		writeError(w, http.StatusInternalServerError, status.Message)
		return
	}
	group := r.PathValue("group")
	names := make([]string, 0)
	for _, process := range status.Processes {
		if process.Group == group {
			names = append(names, process.Name)
		}
	}
	if len(names) == 0 {
		writeError(w, http.StatusNotFound, fmt.Sprintf("unknown or empty group %q", group))
		return
	}
	writeControlResponse(w, s.backend.Execute(control.Request{Action: action, Names: names}))
}

// updatePrograms applies mutate to the loaded program set and rewrites the
// MAIN configuration file. Programs contributed by include files stay owned by
// those files: they may pass through unchanged, but modifying or removing one
// is rejected with a pointer to its file.
func (s *Server) updatePrograms(mutate func([]config.Program) ([]config.Program, error)) error {
	s.configMu.Lock()
	defer s.configMu.Unlock()
	cfg, err := config.LoadOrDefault(s.backend.ConfigPath())
	if err != nil {
		return err
	}
	mainPath, err := filepath.Abs(s.backend.ConfigPath())
	if err != nil {
		mainPath = s.backend.ConfigPath()
	}
	// Ownership must be captured before mutate: handlers edit the slice in
	// place, which would erase the Source provenance otherwise.
	included := make(map[string]config.Program)
	for _, program := range cfg.Programs {
		if program.Source != "" && program.Source != mainPath {
			included[program.Name] = program
		}
	}
	next, err := mutate(cfg.Programs)
	if err != nil {
		return err
	}
	kept := make(map[string]struct{}, len(included))
	mainPrograms := make([]config.Program, 0, len(next))
	for _, program := range next {
		if owner, foreign := included[program.Name]; foreign {
			if !reflect.DeepEqual(program, owner) {
				return fmt.Errorf("program %q is defined in include file %s; edit or remove it there instead", program.Name, owner.Source)
			}
			kept[program.Name] = struct{}{}
			continue
		}
		mainPrograms = append(mainPrograms, program)
	}
	for name, owner := range included {
		if _, present := kept[name]; !present {
			return fmt.Errorf("program %q is defined in include file %s; edit or remove it there instead", name, owner.Source)
		}
	}
	cfg.Programs = mainPrograms
	if err := cfg.Validate(); err != nil {
		return err
	}
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(cfg); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	content := append(buffer.Bytes(), '\n')
	if err := writeConfigAtomic(s.backend.ConfigPath(), content); err != nil {
		return err
	}
	response := s.backend.Execute(control.Request{Action: "reload"})
	if !response.OK {
		return errors.New(response.Message)
	}
	return nil
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	program := r.URL.Query().Get("program")
	eventType := r.URL.Query().Get("type")
	fetchLimit := limit
	if program != "" || eventType != "" {
		fetchLimit = 1000
	}
	events := s.backend.Events(after, fetchLimit)
	if program != "" || eventType != "" {
		filtered := make([]supervisor.Event, 0, limit)
		for _, event := range events {
			if program != "" && event.Program != program {
				continue
			}
			if eventType != "" && event.Type != eventType {
				continue
			}
			filtered = append(filtered, event)
			if len(filtered) == limit {
				break
			}
		}
		events = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleLog(w http.ResponseWriter, r *http.Request) {
	path, err := s.logPath(r.PathValue("name"), r.URL.Query().Get("stream"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	lines, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if lines <= 0 || lines > 5000 {
		lines = 300
	}
	content, err := readLastLines(path, lines)
	if err != nil && !os.IsNotExist(err) {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"content": string(content), "path": path})
}

func (s *Server) handleLogStream(w http.ResponseWriter, r *http.Request) {
	path, err := s.logPath(r.PathValue("name"), r.URL.Query().Get("stream"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming is unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Connection", "keep-alive")
	lines, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if lines <= 0 || lines > 5000 {
		lines = 300
	}
	initial, _ := readLastLines(path, lines)
	if len(initial) > 0 {
		initial = append(initial, '\n')
	}
	writeSSE(w, "chunk", string(initial))
	flusher.Flush()

	var file *os.File
	var previous os.FileInfo
	openAtEnd := func(fromStart bool) {
		if file != nil {
			_ = file.Close()
		}
		file, _ = os.Open(path)
		if file != nil {
			previous, _ = file.Stat()
			if !fromStart {
				_, _ = file.Seek(0, io.SeekEnd)
			}
		}
	}
	openAtEnd(false)
	defer func() {
		if file != nil {
			_ = file.Close()
		}
	}()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	buffer := make([]byte, 32*1024)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			current, statErr := os.Stat(path)
			if statErr == nil && (file == nil || previous == nil || !os.SameFile(previous, current)) {
				openAtEnd(true)
			}
			if file == nil {
				continue
			}
			for {
				n, readErr := file.Read(buffer)
				if n > 0 {
					writeSSE(w, "chunk", string(buffer[:n]))
					flusher.Flush()
				}
				if readErr != nil || n == 0 {
					break
				}
			}
		}
	}
}

func (s *Server) logPath(name, stream string) (string, error) {
	response := s.backend.Execute(control.Request{Action: "status", Names: []string{name}})
	if !response.OK || len(response.Processes) != 1 {
		return "", errors.New(response.Message)
	}
	path := response.Processes[0].StdoutLog
	if stream == "stderr" {
		path = response.Processes[0].StderrLog
	}
	if path == "" {
		return "", errors.New("selected log file is not configured")
	}
	return path, nil
}

func (s *Server) handleGetConfig(w http.ResponseWriter, _ *http.Request) {
	content, err := os.ReadFile(s.backend.ConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		content, err = yaml.Marshal(config.DefaultConfig())
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"content": string(content), "path": s.backend.ConfigPath()})
}

func (s *Server) handleValidateConfig(w http.ResponseWriter, r *http.Request) {
	content, err := configContent(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := config.Parse([]byte(content)); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": true})
}

func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	s.configMu.Lock()
	defer s.configMu.Unlock()
	var request struct {
		Content string `json:"content"`
		Apply   bool   `json:"apply"`
	}
	if err := decodeBody(r, &request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	next, err := config.Parse([]byte(request.Content))
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	current, err := config.LoadOrDefault(s.backend.ConfigPath())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	config.ResolvePaths(&next, s.backend.ConfigPath())
	config.ResolvePaths(&current, s.backend.ConfigPath())
	restartRequired := next.Socket != current.Socket || next.StateDir != current.StateDir || next.EventHistory != current.EventHistory || next.Web != current.Web
	if err := writeConfigAtomic(s.backend.ConfigPath(), []byte(request.Content)); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	message := "configuration saved"
	if request.Apply && !restartRequired {
		response := s.backend.Execute(control.Request{Action: "reload"})
		if !response.OK {
			writeError(w, http.StatusInternalServerError, response.Message)
			return
		}
		message = response.Message
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": message, "restart_required": restartRequired})
}

func configContent(r *http.Request) (string, error) {
	var request struct {
		Content string `json:"content"`
	}
	if err := decodeBody(r, &request); err != nil {
		return "", err
	}
	return request.Content, nil
}

func decodeBody(r *http.Request, target any) error {
	const maximum = 2 << 20
	data, err := io.ReadAll(io.LimitReader(r.Body, maximum+1))
	if err != nil {
		return err
	}
	if len(data) > maximum {
		return errors.New("request body exceeds 2 MB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain one JSON value")
	}
	return nil
}

func writeConfigAtomic(path string, content []byte) error {
	mode := os.FileMode(0o644)
	info, err := os.Stat(path)
	if err == nil {
		mode = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if old, readErr := os.ReadFile(path); readErr == nil {
		if err := os.WriteFile(path+".bak", old, mode); err != nil {
			return fmt.Errorf("write config backup: %w", err)
		}
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".pm-config-*")
	if err != nil {
		return err
	}
	tempPath := temporary.Name()
	defer os.Remove(tempPath)
	if err := temporary.Chmod(mode); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(content); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, path)
}

func readLastLines(path string, lines int) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	offset := info.Size()
	data := make([]byte, 0, 4096)
	for offset > 0 && bytes.Count(data, []byte{'\n'}) <= lines {
		chunkSize := int64(4096)
		if offset < chunkSize {
			chunkSize = offset
		}
		offset -= chunkSize
		chunk := make([]byte, chunkSize)
		_, _ = file.ReadAt(chunk, offset)
		data = append(chunk, data...)
	}
	data = bytes.TrimSuffix(data, []byte{'\n'})
	parts := bytes.Split(data, []byte{'\n'})
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return bytes.Join(parts, []byte{'\n'}), nil
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && parsed.Host == r.Host && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

func writeControlResponse(w http.ResponseWriter, response control.Response) {
	if !response.OK {
		writeError(w, http.StatusConflict, response.Message)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func writeSSE(w io.Writer, event string, value any) {
	data, _ := json.Marshal(value)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func displayAddress(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	if host == "127.0.0.1" || host == "::1" || host == "0.0.0.0" || host == "::" {
		host = "localhost"
	}
	return net.JoinHostPort(host, port)
}
