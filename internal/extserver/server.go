// Package extserver implements the host side of the RelayBot extension
// protocol: adapters and plugins dial the host, register a manifest, and then
// exchange JSON commands, events and results over HTTP and SSE.
//
// The host never dials an extension. Registration is the only entry point, so
// extensions behind NAT use exactly the same path as local subprocesses.
package extserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/internal/blobsign"
	"github.com/wisdomLei/relaybot/internal/channelhub"
	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

const (
	defaultHeartbeat        = 15 * time.Second
	defaultMaxEventBytes    = 256 << 10
	defaultMaxEventBatch    = 64
	defaultMaxOutstanding   = 32
	registerBodyLimit       = 1 << 20
	resultBodyLimit         = 4 << 20
	heartbeatMissMultiplier = 3
	dedupePruneThreshold    = 4096
)

// Config controls registration, limits and blob staging. Zero values fall back
// to the documented defaults.
type Config struct {
	BootstrapToken string
	Logger         *slog.Logger

	Heartbeat              time.Duration
	MaxEventBytes          int64
	MaxEventBatch          int
	MaxOutstandingCommands int

	MaxBlobBytes int64
	MaxBlobTotal int64
	// Blobs is the host media store. When nil a bounded in-memory store is used
	// for the lifetime of the process. MaxBlobBytes and MaxBlobTotal bound one
	// upload and the total staging size; zero means no limit.
	Blobs BlobStore

	// BlobSigner verifies signed download URLs on plugin sessions. Adapter
	// sessions keep using their bearer token, so this is only consulted when a
	// plugin session asks for a blob. A nil signer refuses every plugin
	// download (fail closed).
	BlobSigner *blobsign.Signer

	// RemoteAllowlist admits non-loopback registrations. Empty means only
	// loopback clients may register; session traffic is always token-bound.
	RemoteAllowlist []string

	// Events receives validated inbound events. It should not block for long;
	// the HTTP handler waits for it so the extension can retry on failure.
	Events channel.EventSink

	// OnChannel is called for every channel a session declares, and again after
	// a re-registration replaces the previous session. OnChannelRemoved is called
	// when a session ends; it receives the Sender rather than only the id so a
	// stale session can never remove the replacement that took over the channel.
	// Both run outside the server lock.
	OnChannel        func(channelhub.Sender, channel.Account)
	OnChannelRemoved func(channelhub.Sender)

	// AcceptPlugin runs before a plugin session is installed. It lets the
	// runtime reject a conflicting trigger with a 409 instead of accepting a
	// session that can never be dispatched.
	AcceptPlugin func(protocol.Manifest) error

	// AcceptPluginStart runs only when a plugin registers with a runner start
	// token. It reconciles the runtime manifest with the installed package so a
	// replaced binary cannot register a different version, permissions or tools
	// than the administrator approved. Bootstrap-token registrations skip it.
	AcceptPluginStart func(protocol.Manifest) error

	// OnPlugin is called after a plugin session is installed and after any
	// replaced session has closed. OnPluginRemoved is called when a session
	// ends; the receiver must compare session identity so a replaced session
	// cannot unregister its live replacement.
	OnPlugin        func(PluginSession)
	OnPluginRemoved func(PluginSession)

	// Calls implements the host services whitelist. It runs outside the server
	// lock. A nil handler makes /calls answer 503.
	Calls func(ctx context.Context, session PluginSession, capability string, payload json.RawMessage) (json.RawMessage, error)

	// Pages stores a plugin's replaced page table. It runs outside the server
	// lock and returns the accepted list. A nil handler makes /pages answer 503.
	Pages func(ctx context.Context, session PluginSession, pages []protocol.PageDescriptor) ([]protocol.PageDescriptor, error)

	// SelfPageAddresses are the host's own listeners (host:port). A plugin page
	// that addresses one of them is rejected: the panel is not a plugin page.
	SelfPageAddresses []string

	// PagesDisabled rolls pages v1 back: the feature is not advertised, manifest
	// pages are refused and /pages answers 404.
	PagesDisabled bool
}

type Server struct {
	cfg    Config
	logger *slog.Logger
	blobs  BlobStore
	mux    *http.ServeMux

	mu        sync.Mutex
	sessions  map[string]*Session
	byAdapter map[string]*Session
	dedupe    map[string]time.Time
	// startTokens are short-lived registration credentials issued for one
	// runner-started plugin. They are independent of the bootstrap token.
	startTokens map[string]startToken

	stop      chan struct{}
	closeOnce sync.Once
}

func New(cfg Config) (*Server, error) {
	if strings.TrimSpace(cfg.BootstrapToken) == "" {
		return nil, errors.New("extserver: bootstrap token is required")
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = defaultHeartbeat
	}
	if cfg.MaxEventBytes <= 0 {
		cfg.MaxEventBytes = defaultMaxEventBytes
	}
	if cfg.MaxEventBatch <= 0 {
		cfg.MaxEventBatch = defaultMaxEventBatch
	}
	if cfg.MaxOutstandingCommands <= 0 {
		cfg.MaxOutstandingCommands = defaultMaxOutstanding
	}
	if _, err := parseAllowlist(cfg.RemoteAllowlist); err != nil {
		return nil, err
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	blobs := cfg.Blobs
	if blobs == nil {
		blobs = NewMemoryBlobStore(cfg.MaxBlobBytes, cfg.MaxBlobTotal, 15*time.Minute)
	}
	server := &Server{
		cfg:       cfg,
		logger:    logger,
		blobs:     blobs,
		sessions:  make(map[string]*Session),
		byAdapter: make(map[string]*Session),
		dedupe:    make(map[string]time.Time),
		stop:      make(chan struct{}),
	}
	server.mux = server.routes()
	go server.reap()
	return server, nil
}

func (s *Server) Handler() http.Handler { return s.mux }

// Close stops session reaping and closes every live session. Pending commands
// fail with ErrUnavailable.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		close(s.stop)
		s.mu.Lock()
		sessions := make([]*Session, 0, len(s.sessions))
		for _, session := range s.sessions {
			sessions = append(sessions, session)
		}
		s.sessions = make(map[string]*Session)
		s.byAdapter = make(map[string]*Session)
		s.mu.Unlock()
		for _, session := range sessions {
			session.close()
		}
	})
	return nil
}

func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/register", s.handleRegister)
	mux.HandleFunc("GET /v1/sessions/{id}/commands", s.handleCommands)
	mux.HandleFunc("POST /v1/sessions/{id}/results", s.handleResult)
	mux.HandleFunc("POST /v1/sessions/{id}/events", s.handleEvents)
	mux.HandleFunc("POST /v1/sessions/{id}/calls", s.handleCall)
	// Pages updates are a plain HTTP endpoint, not an SSE frame: the plugin
	// posts its complete list and gets an accepted list or a rejection back.
	mux.HandleFunc("POST /v1/pages", s.handlePagesUpdate)
	mux.HandleFunc("POST /v1/sessions/{id}/heartbeat", s.handleHeartbeat)
	mux.HandleFunc("DELETE /v1/sessions/{id}", s.handleUnregister)
	mux.HandleFunc("POST /v1/sessions/{id}/blobs", s.handleUploadBlob)
	mux.HandleFunc("GET /v1/sessions/{id}/blobs/{blobId}", s.handleDownloadBlob)
	return mux
}

// Limits is what the host advertises to a freshly registered extension.
func (s *Server) Limits() protocol.Limits {
	return protocol.Limits{
		MaxEventBytes:          s.cfg.MaxEventBytes,
		MaxEventBatch:          s.cfg.MaxEventBatch,
		MaxOutstandingCommands: s.cfg.MaxOutstandingCommands,
	}
}

func (s *Server) handleRegister(writer http.ResponseWriter, request *http.Request) {
	if err := s.checkRemote(request); err != nil {
		writeError(writer, http.StatusForbidden, err.Error())
		return
	}
	body, err := readLimited(request.Body, registerBodyLimit)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err.Error())
		return
	}
	var manifest protocol.Manifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		writeError(writer, http.StatusBadRequest, "manifest is not valid JSON: "+err.Error())
		return
	}
	if err := validateRawPageFields(body); err != nil {
		writeError(writer, http.StatusBadRequest, err.Error())
		return
	}
	if err := manifest.Validate(); err != nil {
		if strings.Contains(err.Error(), "unsupported protocol") {
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusUpgradeRequired)
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"error":     err.Error(),
				"protocols": []string{protocol.Version},
			})
			return
		}
		writeError(writer, http.StatusBadRequest, err.Error())
		return
	}

	if manifest.Kind == protocol.KindPlugin {
		if s.cfg.PagesDisabled && len(manifest.Pages) > 0 {
			writeError(writer, http.StatusBadRequest, "pages are not enabled on this host")
			return
		}
		for _, page := range manifest.Pages {
			if page.URL != "" && protocol.PageURLTargetsHost(page.URL, s.cfg.SelfPageAddresses) {
				writeError(writer, http.StatusBadRequest,
					"plugin page "+page.ID+" addresses the host panel")
				return
			}
		}
	}

	token, hasToken := bearerToken(request)
	if !hasToken {
		writeError(writer, http.StatusUnauthorized, "invalid bootstrap token")
		return
	}
	bootstrap := constantTimeEqual(token, s.cfg.BootstrapToken)
	startToken := manifest.Kind == protocol.KindPlugin && s.validStartToken(token, manifest.ID)
	if !bootstrap && !startToken {
		writeError(writer, http.StatusUnauthorized, "invalid bootstrap token")
		return
	}

	if startToken && s.cfg.AcceptPluginStart != nil {
		if err := s.cfg.AcceptPluginStart(manifest); err != nil {
			writeError(writer, http.StatusConflict, err.Error())
			return
		}
	}

	if manifest.Kind == protocol.KindPlugin && s.cfg.AcceptPlugin != nil {
		if err := s.cfg.AcceptPlugin(manifest); err != nil {
			writeError(writer, http.StatusConflict, err.Error())
			return
		}
	}

	session, replaced := s.installSession(manifest, remoteHost(request.RemoteAddr))
	response := protocol.RegisterResponse{
		Protocol:         protocol.Version,
		SessionID:        session.id,
		Token:            session.token,
		HeartbeatSeconds: int(s.cfg.Heartbeat / time.Second),
		Limits:           s.Limits(),
	}
	if manifest.Kind == protocol.KindPlugin && !s.cfg.PagesDisabled {
		response.Features = []string{protocol.FeaturePagesV1}
	}
	if !bootstrap {
		s.consumeStartToken(token)
	}
	if replaced != nil {
		// The old session's channels disappear before the new ones appear, so a
		// host-side hub never sees two owners for one ChannelID.
		replaced.close()
	}
	s.notifyChannels(session)
	if session.manifest.Kind == protocol.KindPlugin && s.cfg.OnPlugin != nil {
		s.cfg.OnPlugin(session)
	}
	s.logger.Info("extension registered",
		"session", session.id, "extension", manifest.ID, "kind", string(manifest.Kind),
		"channels", len(session.senders), "replaced", replaced != nil)

	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(response)
}

func (s *Server) handleCommands(writer http.ResponseWriter, request *http.Request) {
	session, ok := s.sessionFromRequest(writer, request)
	if !ok {
		return
	}
	flusher, ok := writer.(http.Flusher)
	if !ok {
		writeError(writer, http.StatusInternalServerError, "streaming is not supported")
		return
	}
	if !session.claimStream() {
		writeError(writer, http.StatusConflict, "a command stream is already open")
		return
	}
	defer session.releaseStream()
	// The client holds exactly one long-lived stream for its lifetime. When the
	// stream ends the process has exited or can no longer reach the host;
	// waiting for the heartbeat timeout would keep a stopped plugin listed as
	// online for up to 45 seconds.
	defer session.close()

	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("Connection", "keep-alive")
	writer.WriteHeader(http.StatusOK)
	flusher.Flush()

	ticker := time.NewTicker(s.cfg.Heartbeat / 2)
	defer ticker.Stop()
	for {
		select {
		case frame := <-session.commands:
			if !writeFrame(writer, frame) {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			// SSE comments keep intermediaries from closing an idle stream.
			if _, err := writer.Write([]byte(": heartbeat\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case <-request.Context().Done():
			return
		case <-session.closed:
			return
		}
	}
}

func (s *Server) handleResult(writer http.ResponseWriter, request *http.Request) {
	session, ok := s.sessionFromRequest(writer, request)
	if !ok {
		return
	}
	body, err := readLimited(request.Body, resultBodyLimit)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err.Error())
		return
	}
	var frame protocol.Frame
	if err := json.Unmarshal(body, &frame); err != nil {
		writeError(writer, http.StatusBadRequest, "result is not valid JSON: "+err.Error())
		return
	}
	if frame.Type != protocol.FrameResult && frame.Type != protocol.FrameToolResult &&
		frame.Type != protocol.FrameLoginQR && frame.Type != protocol.FrameLoginStatus {
		writeError(writer, http.StatusBadRequest, "expected a result frame")
		return
	}
	if !session.deliverResult(frame) {
		writeError(writer, http.StatusNotFound, "unknown or expired command")
		return
	}
	writer.WriteHeader(http.StatusAccepted)
}

func (s *Server) handleEvents(writer http.ResponseWriter, request *http.Request) {
	session, ok := s.sessionFromRequest(writer, request)
	if !ok {
		return
	}
	body, err := readLimited(request.Body, s.cfg.MaxEventBytes)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err.Error())
		return
	}
	var batch protocol.EventBatch
	if err := json.Unmarshal(body, &batch); err != nil {
		writeError(writer, http.StatusBadRequest, "event batch is not valid JSON: "+err.Error())
		return
	}
	if len(batch.Events) == 0 {
		writer.WriteHeader(http.StatusNoContent)
		return
	}
	if len(batch.Events) > s.cfg.MaxEventBatch {
		writeError(writer, http.StatusBadRequest,
			fmt.Sprintf("event batch exceeds %d entries", s.cfg.MaxEventBatch))
		return
	}
	if s.cfg.Events == nil {
		writeError(writer, http.StatusServiceUnavailable, "host event sink is not ready")
		return
	}

	events := make([]channel.Event, 0, len(batch.Events))
	keys := make([]string, 0, len(batch.Events))
	for _, wire := range batch.Events {
		event, err := protocol.EventFromWire(wire)
		if err != nil {
			writeError(writer, http.StatusBadRequest, err.Error())
			return
		}
		if err := session.acceptsEvent(event); err != nil {
			writeError(writer, http.StatusBadRequest, err.Error())
			return
		}
		key := session.adapterID + "\x00" + event.ID
		if !s.claimEvent(key) {
			continue
		}
		events = append(events, event)
		keys = append(keys, key)
	}
	for index, event := range events {
		if err := s.cfg.Events.Submit(request.Context(), event); err != nil {
			for _, key := range keys[index:] {
				s.releaseEvent(key)
			}
			if errors.Is(err, channel.ErrBackpressure) {
				// 429 is the retry signal the protocol promises: the adapter
				// must back off and resubmit rather than drop the event.
				writer.Header().Set("Retry-After", "1")
				writeError(writer, http.StatusTooManyRequests,
					"host ingest queue is full; retry after a short backoff")
				return
			}
			writeError(writer, http.StatusServiceUnavailable, "host rejected the event: "+err.Error())
			return
		}
	}
	writer.WriteHeader(http.StatusAccepted)
}

func (s *Server) handleCall(writer http.ResponseWriter, request *http.Request) {
	session, ok := s.sessionFromRequest(writer, request)
	if !ok {
		return
	}
	if session.manifest.Kind != protocol.KindPlugin {
		writeError(writer, http.StatusForbidden, "only plugin sessions may call host services")
		return
	}
	if s.cfg.Calls == nil {
		writeError(writer, http.StatusServiceUnavailable, "host services are not ready")
		return
	}
	body, err := readLimited(request.Body, resultBodyLimit)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err.Error())
		return
	}
	var call protocol.Call
	if err := json.Unmarshal(body, &call); err != nil {
		writeError(writer, http.StatusBadRequest, "call is not valid JSON: "+err.Error())
		return
	}
	if strings.TrimSpace(call.Capability) == "" {
		writeError(writer, http.StatusBadRequest, "capability is required")
		return
	}
	payload, err := s.cfg.Calls(request.Context(), session, call.Capability, call.Payload)
	writer.Header().Set("Content-Type", "application/json")
	if err != nil {
		_ = json.NewEncoder(writer).Encode(protocol.CallResponse{OK: false, Error: protocol.FromError(err)})
		return
	}
	if payload == nil {
		payload = json.RawMessage(`{}`)
	}
	_ = json.NewEncoder(writer).Encode(protocol.CallResponse{OK: true, Payload: payload})
}

// handlePagesUpdate replaces a plugin's whole page table through POST /v1/pages.
// The session bearer token identifies the plugin, the body is {"pages":[...]},
// validation is all-or-nothing and the 200 answer carries the accepted list.
func (s *Server) handlePagesUpdate(writer http.ResponseWriter, request *http.Request) {
	session, ok := s.sessionFromToken(writer, request)
	if !ok {
		return
	}
	if s.cfg.PagesDisabled {
		http.NotFound(writer, request)
		return
	}
	if session.manifest.Kind != protocol.KindPlugin {
		writeError(writer, http.StatusForbidden, "only plugin sessions may update pages")
		return
	}
	if s.cfg.Pages == nil {
		writeError(writer, http.StatusServiceUnavailable, "plugin pages are not ready")
		return
	}
	body, err := readLimited(request.Body, registerBodyLimit)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err.Error())
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var update protocol.PagesUpdate
	if err := decoder.Decode(&update); err != nil {
		writeError(writer, http.StatusBadRequest, "pages body is not valid JSON: "+err.Error())
		return
	}
	rejected := protocol.ValidatePagesDetailed(update.Pages)
	for index, page := range update.Pages {
		if page.URL != "" && protocol.PageURLTargetsHost(page.URL, s.cfg.SelfPageAddresses) {
			rejected = append(rejected, protocol.PageRejection{
				Index: index, ID: page.ID, Reason: "page url addresses the host panel",
			})
		}
	}
	if len(rejected) > 0 {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(writer).Encode(protocol.PagesUpdateError{
			Error: protocol.PagesUpdateErrorCode, Rejected: rejected,
		})
		return
	}
	accepted, err := s.cfg.Pages(request.Context(), session, update.Pages)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, channel.ErrRateLimited):
			status = http.StatusTooManyRequests
			writer.Header().Set("Retry-After", "60")
		case errors.Is(err, channel.ErrPermission):
			status = http.StatusForbidden
		case errors.Is(err, channel.ErrUnavailable):
			status = http.StatusServiceUnavailable
		}
		writeError(writer, status, err.Error())
		return
	}
	if accepted == nil {
		accepted = []protocol.PageDescriptor{}
	}
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(protocol.PagesUpdateResponse{Pages: accepted})
}

// sessionFromToken authenticates a session by its bearer token alone. POST
// /v1/pages has no session id in the path; the token is the identity.
func (s *Server) sessionFromToken(writer http.ResponseWriter, request *http.Request) (*Session, bool) {
	token, ok := bearerToken(request)
	if !ok {
		writeError(writer, http.StatusUnauthorized, "missing session token")
		return nil, false
	}
	s.mu.Lock()
	var found *Session
	for _, session := range s.sessions {
		if session.tokenMatches(token) {
			found = session
			break
		}
	}
	s.mu.Unlock()
	if found == nil {
		writeError(writer, http.StatusUnauthorized, "invalid session")
		return nil, false
	}
	return found, true
}

// validateRawPageFields rejects page objects with unknown members before the
// manifest is accepted. Only pages are strict; an old manifest with fields this
// host does not know keeps registering exactly as before.
func validateRawPageFields(body []byte) error {
	var holder struct {
		Pages json.RawMessage `json:"pages"`
	}
	if len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, &holder); err != nil {
		return nil // The manifest decode reports the real syntax error.
	}
	if len(holder.Pages) == 0 {
		return nil
	}
	return protocol.ValidatePageFields(holder.Pages)
}

func (s *Server) handleHeartbeat(writer http.ResponseWriter, request *http.Request) {
	session, ok := s.sessionFromRequest(writer, request)
	if !ok {
		return
	}
	session.touch()
	writer.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUnregister(writer http.ResponseWriter, request *http.Request) {
	session, ok := s.sessionFromRequest(writer, request)
	if !ok {
		return
	}
	session.close()
	writer.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUploadBlob(writer http.ResponseWriter, request *http.Request) {
	if _, ok := s.sessionFromRequest(writer, request); !ok {
		return
	}
	body, err := readLimited(request.Body, s.cfg.MaxBlobBytes)
	if err != nil {
		writeError(writer, http.StatusRequestEntityTooLarge, err.Error())
		return
	}
	if len(body) == 0 {
		writeError(writer, http.StatusBadRequest, "blob is empty")
		return
	}
	blob, err := s.blobs.Put(request.Context(), body, channel.BlobMeta{
		MIME: request.Header.Get("Content-Type"),
		TTL:  15 * time.Minute,
	})
	if err != nil {
		writeError(writer, http.StatusInsufficientStorage, err.Error())
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(map[string]any{
		"blobId":    blob.ID,
		"size":      blob.Size,
		"mediaType": blob.MIME,
		"expiresAt": blob.ExpiresAt,
	})
}

func (s *Server) handleDownloadBlob(writer http.ResponseWriter, request *http.Request) {
	session, ok := s.sessionFromRequest(writer, request)
	if !ok {
		return
	}
	blobID := request.PathValue("blobId")
	switch session.Kind() {
	case protocol.KindAdapter:
		// Adapters keep the existing bearer-token download: outbound media is
		// staged by the host and fetched by the adapter with its session token.
	case protocol.KindPlugin:
		if !s.signedDownloadValid(session, blobID, request) {
			writeError(writer, http.StatusForbidden, "blob download requires a valid signature")
			return
		}
	default:
		writeError(writer, http.StatusForbidden, "session kind may not download blobs")
		return
	}
	blob, data, err := s.blobs.Read(request.Context(), blobID)
	if err != nil {
		writeError(writer, http.StatusNotFound, err.Error())
		return
	}
	if blob.MIME != "" {
		writer.Header().Set("Content-Type", blob.MIME)
	}
	writer.Header().Set("Content-Length", fmt.Sprint(len(data)))
	_, _ = writer.Write(data)
}

// signedDownloadValid checks the exp/sig/conversation query a plugin received
// from media.read. The signature is bound to the blob, the plugin's extension
// ID and the authorized conversation, so a plugin cannot reuse another
// plugin's URL or point it at a different blob.
func (s *Server) signedDownloadValid(session *Session, blobID string, request *http.Request) bool {
	if s.cfg.BlobSigner == nil {
		return false
	}
	query := request.URL.Query()
	signature := query.Get("sig")
	expiryText := query.Get("exp")
	if signature == "" || expiryText == "" {
		return false
	}
	expiry, err := strconv.ParseInt(expiryText, 10, 64)
	if err != nil {
		return false
	}
	return s.cfg.BlobSigner.Verify(blobID, session.ExtensionID(), query.Get("conversation"), expiry, signature)
}

// sessionFromRequest authenticates the bearer token and confirms the session id
// in the path belongs to it.
func (s *Server) sessionFromRequest(writer http.ResponseWriter, request *http.Request) (*Session, bool) {
	id := request.PathValue("id")
	token, ok := bearerToken(request)
	if !ok {
		writeError(writer, http.StatusUnauthorized, "missing session token")
		return nil, false
	}
	s.mu.Lock()
	session := s.sessions[id]
	s.mu.Unlock()
	if session == nil || !session.tokenMatches(token) {
		writeError(writer, http.StatusUnauthorized, "invalid session")
		return nil, false
	}
	return session, true
}

func (s *Server) bootstrapAuthorized(request *http.Request) bool {
	token, ok := bearerToken(request)
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.BootstrapToken)) == 1
}

func bearerToken(request *http.Request) (string, bool) {
	value := strings.TrimSpace(request.Header.Get("Authorization"))
	const prefix = "Bearer "
	if !strings.HasPrefix(value, prefix) {
		return "", false
	}
	token := strings.TrimSpace(strings.TrimPrefix(value, prefix))
	return token, token != ""
}

func (s *Server) checkRemote(request *http.Request) error {
	host := remoteHost(request.RemoteAddr)
	address, err := netip.ParseAddr(host)
	if err != nil {
		return errors.New("extension registration has no usable remote address")
	}
	if address.IsLoopback() {
		return nil
	}
	allowlist, err := parseAllowlist(s.cfg.RemoteAllowlist)
	if err != nil {
		return err
	}
	for _, prefix := range allowlist {
		if prefix.Contains(address) {
			return nil
		}
	}
	return fmt.Errorf("remote registration from %s is not allowed", host)
}

func parseAllowlist(values []string) ([]netip.Prefix, error) {
	result := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("extserver: invalid remote allowlist entry %q: %w", value, err)
		}
		result = append(result, prefix)
	}
	return result, nil
}

func remoteHost(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	return host
}

func writeFrame(writer http.ResponseWriter, frame protocol.Frame) bool {
	data, err := json.Marshal(frame)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(writer, "data: %s\n\n", data); err != nil {
		return false
	}
	return true
}

func writeError(writer http.ResponseWriter, status int, message string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(map[string]string{"error": message})
}

// readLimited reads a body up to limit bytes. A non-positive limit means the
// body is read in full; callers use zero for the no-quota media store.
func readLimited(body io.ReadCloser, limit int64) ([]byte, error) {
	defer body.Close()
	var reader io.Reader = body
	if limit > 0 {
		reader = io.LimitReader(body, limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	if limit > 0 && int64(len(data)) > limit {
		return nil, fmt.Errorf("request body exceeds %d bytes", limit)
	}
	return data, nil
}

func randomID(prefix string, size int) string {
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		panic("extserver: crypto/rand failed: " + err.Error())
	}
	return prefix + hex.EncodeToString(buffer)
}

func (s *Server) notifyChannels(session *Session) {
	if s.cfg.OnChannel == nil {
		return
	}
	for _, sender := range session.senderList() {
		s.cfg.OnChannel(sender, session.accounts[sender.ID()])
	}
}

func (s *Server) reap() {
	ticker := time.NewTicker(s.cfg.Heartbeat)
	defer ticker.Stop()
	deadline := heartbeatMissMultiplier * s.cfg.Heartbeat
	for {
		select {
		case <-s.stop:
			return
		case now := <-ticker.C:
			s.mu.Lock()
			var expired []*Session
			for _, session := range s.sessions {
				if now.Sub(session.lastSeen()) > deadline {
					expired = append(expired, session)
				}
			}
			s.mu.Unlock()
			for _, session := range expired {
				s.logger.Warn("extension session timed out", "session", session.id, "extension", session.adapterID)
				session.close()
			}
		}
	}
}

func (s *Server) claimEvent(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.dedupe[key]; exists {
		return false
	}
	if len(s.dedupe) >= dedupePruneThreshold {
		cutoff := time.Now().Add(-time.Hour)
		for existing, seenAt := range s.dedupe {
			if seenAt.Before(cutoff) {
				delete(s.dedupe, existing)
			}
		}
	}
	s.dedupe[key] = time.Now()
	return true
}

func (s *Server) releaseEvent(key string) {
	s.mu.Lock()
	delete(s.dedupe, key)
	s.mu.Unlock()
}
