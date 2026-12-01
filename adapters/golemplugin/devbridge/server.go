package devbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"relaybot/adapters/golemplugin/devbridge/protocol"
	"relaybot/internal/security"
)

const (
	registerBodyLimit = 512 << 10
	defaultBodyLimit  = 1 << 20
	mediaBodyLimit    = 32 << 20
)

// Server serves the loopback-only development bridge HTTP API.
type Server struct {
	addr     string
	token    string
	registry *Registry
	logger   *slog.Logger
	listener net.Listener
	http     *http.Server
}

// NewServer binds the configured loopback address and prepares routes.
func NewServer(addr, token string, registry *Registry, logger *slog.Logger) (*Server, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("development bridge token is empty")
	}
	if err := validateLoopbackAddr(addr); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen dev bridge %s: %w", addr, err)
	}
	server := &Server{
		addr: addr, token: token, registry: registry,
		logger: logger.With("component", "devbridge"), listener: listener,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/register", server.auth(server.handleRegister))
	mux.HandleFunc("GET /v1/sessions/{id}/stream", server.auth(server.handleStream))
	mux.HandleFunc("POST /v1/sessions/{id}/results", server.auth(server.handleResult))
	mux.HandleFunc("POST /v1/sessions/{id}/host/invoke", server.auth(server.handleHostInvoke))
	mux.HandleFunc("DELETE /v1/sessions/{id}", server.auth(server.handleClose))
	server.http = &http.Server{
		Handler:           server.recoverer(mux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// SSE streams are long-lived; per-frame deadlines are set by streamWriter.
		WriteTimeout:   0,
		IdleTimeout:    0,
		MaxHeaderBytes: 1 << 20,
	}
	return server, nil
}

// Addr returns the bound listen address.
func (s *Server) Addr() string {
	if s == nil || s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

// Run serves until ctx is cancelled or the server is shut down.
func (s *Server) Run(ctx context.Context) error {
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.Shutdown(shutdownCtx)
	}()
	s.logger.Info("development bridge listening", "addr", s.Addr())
	if err := s.http.Serve(s.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown stops accepting connections and waits for handlers.
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil || s.http == nil {
		return nil
	}
	return s.http.Shutdown(ctx)
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !loopbackRemote(r.RemoteAddr) {
			s.logger.Warn("rejected non-loopback dev bridge request", "remote", r.RemoteAddr)
			writeBridgeError(w, errForbidden("non_loopback", "development bridge only accepts loopback clients"))
			return
		}
		if !security.EqualToken(bearerToken(r), s.token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="relaybot-devbridge"`)
			writeBridgeError(w, errUnauthorized("a valid bearer token is required"))
			return
		}
		next(w, r)
	}
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if value := recover(); value != nil {
				s.logger.Error("dev bridge handler panic", "panic", value, "path", r.URL.Path)
				writeBridgeError(w, &BridgeError{
					Status: http.StatusInternalServerError, Code: "internal", Message: "internal bridge error",
				})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var request protocol.RegisterRequest
	if bridgeErr := decodeJSON(w, r, &request, registerBodyLimit); bridgeErr != nil {
		writeBridgeError(w, bridgeErr)
		return
	}
	response, bridgeErr := s.registry.Register(r.Context(), request, r.RemoteAddr)
	if bridgeErr != nil {
		writeBridgeError(w, bridgeErr)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if bridgeErr := s.registry.Stream(r.Context(), sessionID, w); bridgeErr != nil {
		writeBridgeError(w, bridgeErr)
	}
}

func (s *Server) handleResult(w http.ResponseWriter, r *http.Request) {
	var request protocol.ResultRequest
	if bridgeErr := decodeJSON(w, r, &request, defaultBodyLimit); bridgeErr != nil {
		writeBridgeError(w, bridgeErr)
		return
	}
	if bridgeErr := s.registry.SubmitResult(r.Context(), r.PathValue("id"), request); bridgeErr != nil {
		writeBridgeError(w, bridgeErr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleHostInvoke serves every host capability through one endpoint. The
// media body limit covers image uploads sent inside params.
func (s *Server) handleHostInvoke(w http.ResponseWriter, r *http.Request) {
	var request protocol.HostInvokeRequest
	if bridgeErr := decodeJSON(w, r, &request, mediaBodyLimit); bridgeErr != nil {
		writeBridgeError(w, bridgeErr)
		return
	}
	response, bridgeErr := s.registry.HostInvoke(r.Context(), r.PathValue("id"), request)
	if bridgeErr != nil {
		writeBridgeError(w, bridgeErr)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleClose(w http.ResponseWriter, r *http.Request) {
	s.registry.CloseSession(r.Context(), r.PathValue("id"), "client_closed")
	w.WriteHeader(http.StatusNoContent)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any, limit int64) *BridgeError {
	contentType := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if contentType != "" && !strings.HasPrefix(contentType, "application/json") {
		return errBadRequest("invalid_content_type", "Content-Type must be application/json")
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return errPayloadTooLarge("request body is too large")
		}
		return errBadRequest("invalid_json", err.Error())
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errBadRequest("invalid_json", "request body must contain exactly one JSON value")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeBridgeError(w http.ResponseWriter, err *BridgeError) {
	if err == nil {
		err = &BridgeError{Status: http.StatusInternalServerError, Code: "internal", Message: "internal bridge error"}
	}
	writeJSON(w, err.Status, err.toResponse())
}

func validateLoopbackAddr(addr string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("dev bridge address must be host:port: %w", err)
	}
	if host == "" || port == "" {
		return errors.New("dev bridge address must bind explicitly to a loopback address")
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("dev bridge must use a loopback address, got %q", host)
	}
	return nil
}

func loopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		return false
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
