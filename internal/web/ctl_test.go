package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

const ctlTestToken = "ctl-test-token"

// ctlTestController implements the slice of PluginController the control API
// drives. It records every call so idempotency and serialization are visible.
type ctlTestController struct {
	mu          sync.Mutex
	installs    []PluginInstallView
	runner      bool
	status      map[string]PluginProcessView
	statusErr   map[string]error
	logText     string
	logTails    []int
	startCalls  int
	stopCalls   int
	restartCall int
	startErr    error
	stopErr     error
	restartErr  error
	logsErr     error
	delay       time.Duration
	inFlight    int
	maxInFlight int
}

func newCtlTestController(installs ...PluginInstallView) *ctlTestController {
	return &ctlTestController{
		installs:  installs,
		runner:    true,
		status:    make(map[string]PluginProcessView),
		statusErr: make(map[string]error),
		logText:   "line one\nline two\n",
	}
}

func (c *ctlTestController) InstallPackage(context.Context, string) (PluginInstallView, error) {
	return PluginInstallView{}, nil
}

func (c *ctlTestController) PreviewPackage(string) (PluginPackagePreview, error) {
	return PluginPackagePreview{}, nil
}

func (c *ctlTestController) Start(_ context.Context, pluginID string) error {
	c.enter()
	defer c.exit()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.startCalls++
	if c.startErr != nil {
		return c.startErr
	}
	c.status[pluginID] = PluginProcessView{Running: true, PID: 4321, StartedAt: time.Now()}
	return nil
}

func (c *ctlTestController) Stop(_ context.Context, pluginID string) error {
	c.enter()
	defer c.exit()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopCalls++
	if c.stopErr != nil {
		return c.stopErr
	}
	c.status[pluginID] = PluginProcessView{Running: false}
	return nil
}

func (c *ctlTestController) Restart(_ context.Context, pluginID string) error {
	c.enter()
	defer c.exit()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restartCall++
	if c.restartErr != nil {
		return c.restartErr
	}
	c.status[pluginID] = PluginProcessView{Running: true, PID: 4322, StartedAt: time.Now()}
	return nil
}

func (c *ctlTestController) Logs(_ context.Context, _ string, tail int) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logTails = append(c.logTails, tail)
	if c.logsErr != nil {
		return "", c.logsErr
	}
	return c.logText, nil
}

func (c *ctlTestController) Status(_ context.Context, pluginID string) (PluginProcessView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.statusErr[pluginID]; err != nil {
		return PluginProcessView{}, err
	}
	return c.status[pluginID], nil
}

func (c *ctlTestController) SetAutostart(context.Context, string, bool) error { return nil }

func (c *ctlTestController) ListInstalled(context.Context) ([]PluginInstallView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]PluginInstallView(nil), c.installs...), nil
}

func (c *ctlTestController) RunnerConfigured() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runner
}

func (c *ctlTestController) enter() {
	c.mu.Lock()
	c.inFlight++
	if c.inFlight > c.maxInFlight {
		c.maxInFlight = c.inFlight
	}
	delay := c.delay
	c.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
}

func (c *ctlTestController) exit() {
	c.mu.Lock()
	c.inFlight--
	c.mu.Unlock()
}

func ctlDemoInstall() PluginInstallView {
	return PluginInstallView{
		ID: "demo", DisplayName: "示例插件", Version: "1.0.0",
		Runtime: "script", Autostart: true, InstalledAt: time.Now(),
		Entry: "index.js", ExecutableHash: "exec-hash", PackageHash: "pkg-hash",
	}
}

func newCtlTestServer(t *testing.T, controller PluginController) *Server {
	t.Helper()
	server := newTestServer(t)
	server.SetCtlToken(ctlTestToken)
	if controller != nil {
		server.SetPluginController(controller)
	}
	return server
}

func ctlRequest(t *testing.T, method, target string) *http.Request {
	t.Helper()
	request := httptest.NewRequest(method, target, nil)
	request.RemoteAddr = "127.0.0.1:55000"
	request.Header.Set("Authorization", "Bearer "+ctlTestToken)
	return request
}

func serveCtl(t *testing.T, server *Server, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	return recorder
}

func decodeCtlError(t *testing.T, recorder *httptest.ResponseRecorder) ctlErrorEnvelope {
	t.Helper()
	var envelope ctlErrorEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("body is not a JSON error envelope: %v\n%s", err, recorder.Body.String())
	}
	return envelope
}

func TestCtlGate(t *testing.T) {
	server := newCtlTestServer(t, newCtlTestController())

	t.Run("loopback with token", func(t *testing.T) {
		recorder := serveCtl(t, server, ctlRequest(t, http.MethodGet, "/ctl/v1/ping"))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
		}
		var ping ctlPingResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &ping); err != nil {
			t.Fatal(err)
		}
		if ping.Version != "1" || ping.PanelVersion != panelVersion {
			t.Fatalf("ping = %+v", ping)
		}
	})

	t.Run("non loopback", func(t *testing.T) {
		request := ctlRequest(t, http.MethodGet, "/ctl/v1/ping")
		request.RemoteAddr = "192.168.1.5:55000"
		recorder := serveCtl(t, server, request)
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d", recorder.Code)
		}
		if code := decodeCtlError(t, recorder).Error.Code; code != "forbidden" {
			t.Fatalf("code = %q", code)
		}
	})

	t.Run("forwarded for is ignored", func(t *testing.T) {
		request := ctlRequest(t, http.MethodGet, "/ctl/v1/ping")
		request.RemoteAddr = "192.168.1.5:55000"
		request.Header.Set("X-Forwarded-For", "127.0.0.1")
		request.Header.Set("X-Real-IP", "127.0.0.1")
		recorder := serveCtl(t, server, request)
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d", recorder.Code)
		}
	})

	t.Run("missing token", func(t *testing.T) {
		request := ctlRequest(t, http.MethodGet, "/ctl/v1/ping")
		request.Header.Del("Authorization")
		recorder := serveCtl(t, server, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", recorder.Code)
		}
	})

	t.Run("wrong token", func(t *testing.T) {
		request := ctlRequest(t, http.MethodGet, "/ctl/v1/ping")
		request.Header.Set("Authorization", "Bearer wrong")
		recorder := serveCtl(t, server, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", recorder.Code)
		}
	})

	t.Run("origin rejected", func(t *testing.T) {
		request := ctlRequest(t, http.MethodGet, "/ctl/v1/ping")
		request.Header.Set("Origin", "http://example.com")
		recorder := serveCtl(t, server, request)
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d", recorder.Code)
		}
	})

	t.Run("group disabled without token", func(t *testing.T) {
		plain := newTestServer(t)
		plain.SetPluginController(newCtlTestController())
		recorder := serveCtl(t, plain, ctlRequest(t, http.MethodGet, "/ctl/v1/ping"))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("status = %d", recorder.Code)
		}
	})
}

func TestCtlListMergesInstallAndStatus(t *testing.T) {
	broken := ctlDemoInstall()
	broken.ID = "broken"
	controller := newCtlTestController(ctlDemoInstall(), broken)
	controller.status["demo"] = PluginProcessView{Running: true, PID: 777}
	controller.statusErr["broken"] = errors.New("runner exploded")

	server := newCtlTestServer(t, controller)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "demo", DisplayName: "示例插件"}}
	})

	recorder := serveCtl(t, server, ctlRequest(t, http.MethodGet, "/ctl/v1/plugins"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		RunnerConfigured bool             `json:"runnerConfigured"`
		Plugins          []map[string]any `json:"plugins"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.RunnerConfigured || len(payload.Plugins) != 2 {
		t.Fatalf("payload = %+v", payload)
	}
	for _, key := range []string{
		"pluginId", "displayName", "version", "runtime", "autostart", "installedAt",
		"entry", "executableHash", "packageHash", "registered", "running", "pid",
		"startedAt", "exitCode", "exitedAt",
	} {
		if _, ok := payload.Plugins[0][key]; !ok {
			t.Fatalf("plugin object missing %q: %v", key, payload.Plugins[0])
		}
	}
	demo := payload.Plugins[0]
	for key, want := range map[string]any{
		"pluginId": "demo", "entry": "index.js", "executableHash": "exec-hash",
		"packageHash": "pkg-hash", "registered": true, "running": true, "pid": float64(777),
	} {
		if demo[key] != want {
			t.Fatalf("demo[%s] = %v, want %v", key, demo[key], want)
		}
	}
	if _, ok := demo["statusError"]; ok {
		t.Fatalf("healthy plugin has statusError: %v", demo)
	}
	if payload.Plugins[1]["statusError"] != "runner exploded" {
		t.Fatalf("broken statusError = %v", payload.Plugins[1]["statusError"])
	}
}

func TestCtlListWithoutRunner(t *testing.T) {
	controller := newCtlTestController(ctlDemoInstall())
	controller.runner = false
	server := newCtlTestServer(t, controller)

	recorder := serveCtl(t, server, ctlRequest(t, http.MethodGet, "/ctl/v1/plugins"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var payload ctlPluginList
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RunnerConfigured {
		t.Fatal("runnerConfigured = true")
	}
	if len(payload.Plugins) != 1 || payload.Plugins[0].StatusError != "runner is not configured" {
		t.Fatalf("plugins = %+v", payload.Plugins)
	}
	if payload.Plugins[0].Running {
		t.Fatal("plugin reported running without a runner")
	}
}

func TestCtlStatusValidation(t *testing.T) {
	controller := newCtlTestController(ctlDemoInstall())
	server := newCtlTestServer(t, controller)

	t.Run("unknown plugin", func(t *testing.T) {
		recorder := serveCtl(t, server, ctlRequest(t, http.MethodGet, "/ctl/v1/plugins/missing"))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("status = %d", recorder.Code)
		}
		if code := decodeCtlError(t, recorder).Error.Code; code != "not_found" {
			t.Fatalf("code = %q", code)
		}
	})

	for _, id := range []string{"Bad", "a", "bad!id", "-leading"} {
		t.Run("invalid id "+id, func(t *testing.T) {
			recorder := serveCtl(t, server, ctlRequest(t, http.MethodGet, "/ctl/v1/plugins/"+id))
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("id %q status = %d", id, recorder.Code)
			}
			if code := decodeCtlError(t, recorder).Error.Code; code != "bad_request" {
				t.Fatalf("code = %q", code)
			}
		})
	}
}

func TestCtlActionIdempotency(t *testing.T) {
	controller := newCtlTestController(ctlDemoInstall())
	server := newCtlTestServer(t, controller)

	// start on a stopped plugin calls the runner.
	for attempt := 0; attempt < 2; attempt++ {
		recorder := serveCtl(t, server, ctlRequest(t, http.MethodPost, "/ctl/v1/plugins/demo/start"))
		if recorder.Code != http.StatusOK {
			t.Fatalf("start attempt %d status = %d body = %s", attempt, recorder.Code, recorder.Body.String())
		}
	}
	controller.mu.Lock()
	if controller.startCalls != 1 {
		t.Fatalf("startCalls = %d, want 1", controller.startCalls)
	}
	controller.mu.Unlock()

	// stop on an already stopped plugin does not call the runner.
	stopped := newCtlTestController(ctlDemoInstall())
	stoppedServer := newCtlTestServer(t, stopped)
	recorder := serveCtl(t, stoppedServer, ctlRequest(t, http.MethodPost, "/ctl/v1/plugins/demo/stop"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("stop status = %d", recorder.Code)
	}
	var status ctlPluginStatus
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Running {
		t.Fatal("stop reported running")
	}
	stopped.mu.Lock()
	if stopped.stopCalls != 0 {
		t.Fatalf("stopCalls = %d, want 0", stopped.stopCalls)
	}
	stopped.mu.Unlock()

	// restart on a stopped plugin is a plain start.
	recorder = serveCtl(t, stoppedServer, ctlRequest(t, http.MethodPost, "/ctl/v1/plugins/demo/restart"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("restart status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	stopped.mu.Lock()
	if stopped.restartCall != 0 || stopped.startCalls != 1 {
		t.Fatalf("restartCall = %d startCalls = %d", stopped.restartCall, stopped.startCalls)
	}
	stopped.mu.Unlock()

	// restart on a running plugin calls the runner's restart.
	recorder = serveCtl(t, stoppedServer, ctlRequest(t, http.MethodPost, "/ctl/v1/plugins/demo/restart"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("second restart status = %d", recorder.Code)
	}
	stopped.mu.Lock()
	if stopped.restartCall != 1 {
		t.Fatalf("restartCall = %d, want 1", stopped.restartCall)
	}
	stopped.mu.Unlock()
}

func TestCtlConcurrentRestartSerializes(t *testing.T) {
	controller := newCtlTestController(ctlDemoInstall())
	controller.delay = 20 * time.Millisecond
	server := newCtlTestServer(t, controller)

	const workers = 2
	var wait sync.WaitGroup
	codes := make([]int, workers)
	for index := 0; index < workers; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			codes[index] = serveCtl(t, server, ctlRequest(t, http.MethodPost,
				"/ctl/v1/plugins/demo/restart")).Code
		}(index)
	}
	wait.Wait()
	for index, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("worker %d status = %d", index, code)
		}
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if controller.maxInFlight != 1 {
		t.Fatalf("maxInFlight = %d, want 1", controller.maxInFlight)
	}
	if controller.startCalls+controller.restartCall != workers {
		t.Fatalf("start+restart = %d, want %d", controller.startCalls+controller.restartCall, workers)
	}
}

func TestCtlAuditRow(t *testing.T) {
	controller := newCtlTestController(ctlDemoInstall())
	server := newCtlTestServer(t, controller)

	request := ctlRequest(t, http.MethodPost, "/ctl/v1/plugins/demo/start")
	request.Header.Set("X-RelayBot-Ctl-Client", "pid=4321")
	if recorder := serveCtl(t, server, request); recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	events, err := server.store.ListAudit(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, event := range events {
		if event.Actor != "ctl:local" {
			continue
		}
		found = true
		if event.Action != "plugin.start" || event.Subject != "demo" {
			t.Fatalf("event = %+v", event)
		}
		if event.Detail != "loopback pid=4321" {
			t.Fatalf("detail = %q", event.Detail)
		}
	}
	if !found {
		t.Fatalf("no ctl:local audit row in %+v", events)
	}

	// A malformed pid hint is recorded as unknown, never trusted.
	unknown := ctlRequest(t, http.MethodPost, "/ctl/v1/plugins/demo/start")
	unknown.Header.Set("X-RelayBot-Ctl-Client", "pid=abc")
	if recorder := serveCtl(t, server, unknown); recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	events, err = server.store.ListAudit(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var sawUnknown bool
	for _, event := range events {
		if event.Detail == "loopback pid=unknown" {
			sawUnknown = true
		}
	}
	if !sawUnknown {
		t.Fatalf("no unknown-pid audit row in %+v", events)
	}
}

func TestCtlRunnerUnavailable(t *testing.T) {
	controller := newCtlTestController(ctlDemoInstall())
	controller.runner = false
	server := newCtlTestServer(t, controller)

	for _, target := range []string{
		"/ctl/v1/plugins/demo/start",
		"/ctl/v1/plugins/demo/stop",
		"/ctl/v1/plugins/demo/restart",
	} {
		recorder := serveCtl(t, server, ctlRequest(t, http.MethodPost, target))
		if recorder.Code != http.StatusConflict {
			t.Fatalf("%s status = %d", target, recorder.Code)
		}
		if code := decodeCtlError(t, recorder).Error.Code; code != "runner_unavailable" {
			t.Fatalf("%s code = %q", target, code)
		}
	}

	recorder := serveCtl(t, server, ctlRequest(t, http.MethodGet, "/ctl/v1/plugins/demo/logs"))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("logs status = %d", recorder.Code)
	}

	// A plugin with no installation record is still a 404, not a runner error.
	recorder = serveCtl(t, server, ctlRequest(t, http.MethodPost, "/ctl/v1/plugins/missing/start"))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("missing status = %d", recorder.Code)
	}
}

func TestCtlLogsTailAndShape(t *testing.T) {
	controller := newCtlTestController(ctlDemoInstall())
	server := newCtlTestServer(t, controller)

	cases := []struct {
		target string
		want   int
	}{
		{"/ctl/v1/plugins/demo/logs", 200},
		{"/ctl/v1/plugins/demo/logs?tail=99999", 2000},
		{"/ctl/v1/plugins/demo/logs?tail=-1", 1},
		{"/ctl/v1/plugins/demo/logs?tail=37", 37},
	}
	for _, tc := range cases {
		recorder := serveCtl(t, server, ctlRequest(t, http.MethodGet, tc.target))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d body = %s", tc.target, recorder.Code, recorder.Body.String())
		}
		var payload ctlLogsResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.PluginID != "demo" || payload.Tail != tc.want || payload.Log != controller.logText {
			t.Fatalf("%s payload = %+v", tc.target, payload)
		}
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	for index, tc := range cases {
		if controller.logTails[index] != tc.want {
			t.Fatalf("%s tail = %d, want %d", tc.target, controller.logTails[index], tc.want)
		}
	}

	recorder := serveCtl(t, server, ctlRequest(t, http.MethodGet, "/ctl/v1/plugins/demo/logs?tail=abc"))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid tail status = %d", recorder.Code)
	}
}

func TestCtlMethodNotAllowed(t *testing.T) {
	server := newCtlTestServer(t, newCtlTestController(ctlDemoInstall()))
	recorder := serveCtl(t, server, ctlRequest(t, http.MethodGet, "/ctl/v1/plugins/demo/start"))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", recorder.Code)
	}
	if allow := recorder.Header().Get("Allow"); allow == "" {
		t.Fatal("405 response has no Allow header")
	}
}

func TestCtlActionErrorMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
		code string
	}{
		{"unavailable", fmt.Errorf("%w: runner gone", channel.ErrUnavailable), http.StatusConflict, "runner_unavailable"},
		{"not found", fmt.Errorf("%w: gone", channel.ErrNotFound), http.StatusNotFound, "not_found"},
		{"internal", errors.New("boom"), http.StatusBadGateway, "internal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			controller := newCtlTestController(ctlDemoInstall())
			controller.startErr = tc.err
			server := newCtlTestServer(t, controller)
			recorder := serveCtl(t, server, ctlRequest(t, http.MethodPost, "/ctl/v1/plugins/demo/start"))
			if recorder.Code != tc.want {
				t.Fatalf("status = %d, want %d", recorder.Code, tc.want)
			}
			if code := decodeCtlError(t, recorder).Error.Code; code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
		})
	}
}

func TestCtlUnknownPath(t *testing.T) {
	server := newCtlTestServer(t, newCtlTestController())
	recorder := serveCtl(t, server, ctlRequest(t, http.MethodGet, "/ctl/v1/nope"))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d", recorder.Code)
	}
}
