package web

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Round 2 of the console rework. Three things are being asserted here, each of
// them a contract between the templates, the stylesheet and the scripts:
//
//   1. a binary setting is drawn as a switch without changing what is posted;
//   2. the theme follows the OS unless the administrator overrode it;
//   3. spacing comes from one scale instead of scattered px values.
//
// They are cheap string assertions because the failure modes are all silent:
// a dropped attribute falls back to a checkbox or a full reload, and nobody
// notices until a screenshot.

// ---- 1. switch semantics ----------------------------------------------------

// The host-service grant is a binary setting that already applies immediately,
// so it is a switch. It must remain the same form posting the same body: the
// server reads `capability` and `granted` and nothing else.
func TestCapabilityGrantIsASwitchThatPostsTheSameBody(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "reader", DisplayName: "读取器"}}
	})
	// One granted and one denied, so both switch states are on the page.
	seedPending(t, server, "reader", "history.query", "message.send")
	if err := server.store.SetPluginCapability(t.Context(), "reader", "history.query", true); err != nil {
		t.Fatal(err)
	}
	if err := server.store.SetPluginCapability(t.Context(), "reader", "message.send", false); err != nil {
		t.Fatal(err)
	}

	body := page(t, server, "/plugins")
	for _, want := range []string{
		`role="switch"`,
		`aria-checked="true"`,
		`aria-checked="false"`,
		`class="switch-track"`,
		`class="switch-thumb"`,
		// The body is unchanged: same action, same fields, same inverse value.
		`action="/plugins/reader/capabilities"`,
		`name="capability" value="history.query"`,
		// A granted service offers the inverse, so the hidden value is 0.
		`name="granted" value="0"`,
		// A denied one offers 1.
		`name="granted" value="1"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("capability switch missing %q", want)
		}
	}
	// The old button labels are gone from the grant column; they would be a
	// second, competing control for the same setting.
	if strings.Contains(body, ">撤销</button>") || strings.Contains(body, ">允许</button>") {
		t.Fatal("the capability row still offers a 撤销/允许 button next to the switch")
	}
	// The bulk action is not a switch: it is a one-shot action, not a state.
	if !strings.Contains(body, "全部撤销") {
		t.Fatal("the revoke-all action was lost")
	}
}

// A switch has to be announced as one, and its state has to be readable
// without seeing the track. aria-checked carries the state; the label names
// the setting and must not change with the state (WAI-ARIA APG).
func TestSwitchCarriesStateAndAStableLabel(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "reader", DisplayName: "读取器"}}
	})
	seedPending(t, server, "reader", "history.query")

	body := page(t, server, "/plugins")
	// Find the capability switch itself, not the first role="switch" on the
	// page: the log auto-follow toggle is one too.
	at := strings.Index(body, `class="switch bare" type="submit" role="switch"`)
	if at < 0 {
		t.Fatal("no capability switch rendered")
	}
	tag := body[strings.LastIndex(body[:at], "<button"):]
	tag = tag[:strings.Index(tag, ">")]
	for _, want := range []string{
		`role="switch"`,
		`aria-checked=`,
		// The label names the service, not "on"/"off".
		"history.query",
	} {
		if !strings.Contains(tag, want) {
			t.Fatalf("switch tag missing %q: %s", want, tag)
		}
	}
	// The decorative track must be hidden from assistive technology, or a
	// screen reader walks into an unlabelled span.
	if !strings.Contains(body, `<span class="switch-track" aria-hidden="true">`) {
		t.Fatal("the switch track is not aria-hidden")
	}
}

// The settings form's boolean field is drawn as a switch but must stay a
// checkbox in the form: the value is posted when the whole form is saved, so
// it must not act on its own, and plugins.js reads .checked and
// data-field-kind="boolean" to build the settings document.
func TestSettingsBooleanStaysACheckboxWithSwitchPresentation(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{
			ID: "reminder", DisplayName: "提醒", HasSettings: true,
			SettingsSchema: []byte(`{"type":"object","properties":{
				"enabled":{"type":"boolean","title":"启用","default":true},
				"minutes":{"type":"integer","title":"提前分钟","minimum":1,"maximum":120,"default":10}
			}}`),
		}}
	})

	body := page(t, server, "/plugins")
	if !strings.Contains(body, `name="field.enabled"`) {
		t.Fatal("the boolean field is not rendered")
	}
	at := strings.Index(body, `name="field.enabled"`)
	tag := body[strings.LastIndex(body[:at], "<input"):]
	tag = tag[:strings.Index(tag, ">")]
	for _, want := range []string{
		`type="checkbox"`,
		`data-field-kind="boolean"`,
		`role="switch"`,
		`class="switch-input"`,
		`checked`,
	} {
		if !strings.Contains(tag, want) {
			t.Fatalf("boolean setting control missing %q: %s", want, tag)
		}
	}
	// A switch that submits immediately would be a different setting.
	if strings.Contains(tag, "onchange") || strings.Contains(tag, "data-live-submit") {
		t.Fatalf("the settings boolean must not submit on its own: %s", tag)
	}
	// The field title must not be a label wrapping a label: that is invalid
	// and would make the title toggle the switch.
	if !strings.Contains(body, `<label class="field-label" for="setting-reminder-enabled">`) {
		t.Fatal("the boolean field title is not a <label for> pointing at the control")
	}
	if strings.Contains(body, `<label class="field">\n            <span>{{.Label}}`) {
		t.Fatal("a settings field still wraps its control in a <label>")
	}
}

// Controls that are not binary toggles must not be turned into switches.
func TestNonBinaryControlsAreNotSwitches(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			// The log panel, and with it the auto-follow toggle, only exists
			// for an adapter the host manages.
			Managed: true, Installed: true, InstalledVersion: "1.0.0",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号", LoginModes: []string{"qr"}}},
		}}
	})
	// An installed-but-offline adapter always renders its uninstall form,
	// which is where the three-way data disposition lives.
	server.SetAdapterController(&fakeAdapterController{
		runner: true,
		installed: []AdapterInstallView{{
			ID: "offline-adapter", DisplayName: "离线适配器", Version: "1.0.0", InstalledAt: time.Now(),
		}},
	})
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "echo", DisplayName: "回声", AccessMode: "blacklist"}}
	})
	seedPending(t, server, "echo", "history.query")

	adapters := page(t, server, "/adapters")
	plugins := page(t, server, "/plugins")

	// Four modes plus "default": a segmented control, not a plain select, and
	// certainly not a switch (the value set is not binary).
	for _, want := range []string{
		`<span class="seg" role="radiogroup" aria-label="触发模式">`,
		`type="radio" name="mode" value=""`,
		`type="radio" name="mode" value="owner"`,
		`type="radio" name="mode" value="addressed"`,
		`type="radio" name="mode" value="ambient"`,
	} {
		if !strings.Contains(adapters, want) {
			t.Fatalf("the channel trigger mode segmented control is missing %q", want)
		}
	}
	// Two opposite strategies, not on/off.
	for _, want := range []string{
		`<span class="seg" role="radiogroup" aria-label="访问模式">`,
		`type="radio" name="mode" value="blacklist"`,
		`type="radio" name="mode" value="whitelist"`,
	} {
		if !strings.Contains(plugins, want) {
			t.Fatalf("the plugin access mode segmented control is missing %q", want)
		}
	}
	// A high-risk widening for the data/send scopes that keeps two labelled
	// radios (scoped|all), posts the same scope=… body, and is drawn as a
	// switch only because binary. A label would bind only its first descendant,
	// so the two radios must sit in a <span>, and the label lives beside the
	// control (the visible "仅读/仅向会话名单" text), not around both radios.
	for _, want := range []string{
		`name="scope" value="scoped"`,
		`name="scope" value="all"`,
		`class="switch-input"`,
		`<span class="switch"`,
	} {
		if !strings.Contains(plugins, want) {
			t.Fatalf("the data/send scope control is missing %q", want)
		}
	}
	if strings.Contains(plugins, `<label class="switch"><input type="radio"`) {
		t.Fatal("a scope switch wraps its two radios in a <label>; only the first radio would be clickable")
	}
	// A confirmation that only takes effect on submit.
	if !strings.Contains(adapters, `type="checkbox" name="confirm" value="1" required data-install-ack`) {
		t.Fatal("the install acknowledgement is no longer a required checkbox")
	}
	// Three dispositions with unequal consequences.
	for _, want := range []string{
		`type="radio" name="data" value="keep"`,
		`type="radio" name="data" value="archive"`,
		`type="radio" name="data" value="delete"`,
	} {
		if !strings.Contains(adapters, want) {
			t.Fatalf("the uninstall data disposition is no longer a radio group: missing %q", want)
		}
	}
	// The process lifecycle is binary, so a managed card offers a switch as its
	// primary control. Restart stays a smaller secondary action beside it, and
	// the autostart flag is a switch of its own. The per-card log viewer is
	// gone: the card links to the unified log window instead.
	for _, want := range []string{
		`class="switch run-switch" type="submit" role="switch" aria-checked="true"`,
		`action="/adapters/wechat-adapter/stop"`,
		`action="/adapters/wechat-adapter/restart"`,
		`action="/adapters/wechat-adapter/autostart"`,
		`name="autostart" value="1"`,
		`href="/logs?source=adapter:wechat-adapter"`,
		`data-log-open-source="adapter:wechat-adapter"`,
	} {
		if !strings.Contains(adapters, want) {
			t.Fatalf("the adapter lifecycle controls are missing %q", want)
		}
	}
	if strings.Contains(adapters, "data-adapter-log") {
		t.Fatal("the adapter card still carries a per-card log viewer")
	}
	if strings.Contains(plugins, "data-plugin-log") {
		t.Fatal("the plugin card still carries a per-card log viewer")
	}
}

// The access page has no binary setting of its own: its only controls are
// selects for channel/conversation/mode and a delete action. This records that
// as a fact so a later change to that page is a deliberate one.
func TestAccessPageHasNoSwitchableSetting(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号"}},
		}}
	})
	body := page(t, server, "/access")
	if strings.Contains(body, `role="switch"`) {
		t.Fatal("the access page grew a switch; its controls are selects and a delete action")
	}
	for _, want := range []string{`<select name="channel"`, `<select name="conversation"`, `<select name="mode">`} {
		if !strings.Contains(body, want) {
			t.Fatalf("access page missing %q", want)
		}
	}
}

// The tool editor builds its own controls from a plugin-supplied schema, so
// its boolean argument has to be a switch there too, and the value must still
// be read from .checked.
func TestToolEditorDrawsBooleanArgumentAsSwitch(t *testing.T) {
	script := readAsset(t, "tools.js")
	for _, want := range []string{
		`control.setAttribute("role", "switch")`,
		`control.className = "switch-input"`,
		`el("span", "switch-track")`,
		`el("span", "switch-thumb")`,
		`aria-hidden`,
		// The value still comes from the checkbox, not from the decoration.
		`args[entry.name] = entry.control.checked`,
		// Ids must be scoped, or two tools sharing an argument name collide.
		`buildForm(schema, idPrefix)`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("tools.js missing %q", want)
		}
	}
	if strings.Contains(script, `control.id = "tool-" + entry.name`) {
		t.Fatal("tools.js still uses an unscoped id for a boolean argument")
	}
}

// ---- 2. theme follows the system -------------------------------------------

// With no stored override the page must track the OS. The stylesheet does that
// work, so the tokens have to be light-dark() pairs and :root has to opt into
// both schemes.
func TestStylesheetFollowsSystemColourScheme(t *testing.T) {
	style := readAsset(t, "console.css")
	if !strings.Contains(style, "color-scheme: light dark") {
		t.Fatal("the stylesheet does not opt into both colour schemes")
	}
	if strings.Count(style, "light-dark(") < 20 {
		t.Fatalf("only %d light-dark() tokens; the theme is not driven by the OS scheme",
			strings.Count(style, "light-dark("))
	}
	// The manual override has to be a colour-scheme pin, which is what makes
	// it win over the OS preference.
	for _, want := range []string{
		`:root[data-theme="light"] { color-scheme: light; }`,
		`:root[data-theme="dark"] { color-scheme: dark; }`,
	} {
		if !strings.Contains(style, want) {
			t.Fatalf("stylesheet missing the override %q", want)
		}
	}
	// A browser without light-dark() must still get a complete light theme
	// rather than undefined custom properties.
	if !strings.Contains(style, "--bg: #f5f6f8;") {
		t.Fatal("the colour tokens have no plain fallback for a browser without light-dark()")
	}
}

// The script must not write data-theme until the administrator has chosen an
// override; writing it on load would pin the page and stop it following the OS.
func TestThemeScriptOnlyWritesAnOverrideWhenChosen(t *testing.T) {
	script := readAsset(t, "theme.js")
	for _, want := range []string{
		// "system" is the absence of an attribute, not a theme value.
		`root.removeAttribute("data-theme")`,
		`root.setAttribute("data-theme", mode)`,
		`var MODES = ["system", "light", "dark"]`,
		// Listening for an OS change is what keeps the button honest.
		`query.addEventListener("change", label)`,
		`"(prefers-color-scheme: dark)"`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("theme.js missing %q", want)
		}
	}
	// A stored value from an older build is still a valid override.
	if !strings.Contains(script, `MODES.indexOf(value) >= 0`) {
		t.Fatal("theme.js no longer accepts a stored light/dark value from an earlier build")
	}
	// It must apply before paint, or a dark-mode visitor sees a white flash.
	if !strings.Contains(readTemplate(t, "layout.html"), `<script src="/assets/theme.js?v={{.Version}}"></script>`) {
		t.Fatal("theme.js is no longer loaded in <head>")
	}
	if !strings.Contains(readTemplate(t, "layout.html"), `<meta name="color-scheme" content="light dark">`) {
		t.Fatal("layout does not declare color-scheme, so the first paint is unthemed")
	}
}

// The toggle is a three-state control and has to say which state it is in.
func TestThemeToggleOffersFollowSystemAndNamesItsMode(t *testing.T) {
	layout := readTemplate(t, "layout.html")
	for _, want := range []string{
		`data-theme-toggle`,
		`data-theme-mode="system"`,
		`class="icon-auto"`,
	} {
		if !strings.Contains(layout, want) {
			t.Fatalf("layout theme toggle missing %q", want)
		}
	}
	script := readAsset(t, "theme.js")
	for _, want := range []string{
		`主题：跟随系统`,
		`主题：浅色`,
		`主题：深色`,
		`aria-label`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("theme.js does not name the current mode: missing %q", want)
		}
	}
}

// The stylesheet is a separate asset now, so it has to be served and linked.
func TestStylesheetIsServedAndLinked(t *testing.T) {
	server := newTestServer(t)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/assets/console.css"))
	if recorder.Code != 200 {
		t.Fatalf("console.css status = %d", recorder.Code)
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "text/css") {
		t.Fatalf("console.css content type = %q", contentType)
	}
	// The login page needs it before a session exists.
	anonymous := httptest.NewRecorder()
	server.Handler().ServeHTTP(anonymous, httptest.NewRequest("GET", "/assets/console.css", nil))
	if anonymous.Code != 200 {
		t.Fatalf("console.css is not public: status = %d", anonymous.Code)
	}
}

// ---- 3. spacing and tokens --------------------------------------------------

var spacingScale = []string{
	"--space-1: 4px", "--space-2: 8px", "--space-3: 12px", "--space-4: 16px",
	"--space-5: 20px", "--space-6: 24px", "--space-8: 32px", "--space-10: 40px",
}

// One spacing scale, one type scale, one radius scale: the components have to
// take their values from them.
func TestStylesheetDefinesTheDesignTokens(t *testing.T) {
	style := readAsset(t, "console.css")
	for _, want := range spacingScale {
		if !strings.Contains(style, want) {
			t.Fatalf("stylesheet missing the spacing token %q", want)
		}
	}
	for _, want := range []string{
		"--fs-xs: 12px", "--lh-xs: 16px",
		"--fs-sm: 14px", "--lh-sm: 20px",
		"--fs-base: 14px", "--lh-base: 20px",
		"--fs-md: 16px", "--lh-md: 24px",
		"--fs-lg: 22px", "--lh-lg: 28px",
		"--radius-xs: 4px", "--radius-sm: 6px", "--radius: 8px",
		"--radius-lg: 12px", "--radius-full: 999px",
		"--control-h: 32px", "--control-h-sm: 24px", "--control-h-lg: 40px",
	} {
		if !strings.Contains(style, want) {
			t.Fatalf("stylesheet missing the token %q", want)
		}
	}
	// The first round's off-grid gap tokens must be gone, not merely unused.
	for _, gone := range []string{"--gap-1", "--gap-2", "--gap-3", "--gap-4"} {
		if strings.Contains(style, gone) {
			t.Fatalf("stylesheet still defines %q, which is off the 4px grid", gone)
		}
	}
}

// The point of the scale is that components use it. A bare px in a component's
// margin, padding or gap is exactly what the tokens replace, so none may remain
// outside the token definitions themselves.
func TestComponentsTakeSpacingFromTheScale(t *testing.T) {
	style := readAsset(t, "console.css")
	for _, offender := range bareSpacingOutsideMedia(style) {
		t.Errorf("component spacing is not on the scale: %s", offender)
	}
}

// bareSpacingOutsideMedia returns declarations that set margin, padding or gap
// with a bare px value, ignoring comments, the :root token blocks and any
// @media block.
func bareSpacingOutsideMedia(style string) []string {
	var offenders []string
	comments := regexp.MustCompile(`(?s)/\*.*?\*/`)
	clean := comments.ReplaceAllString(style, "")

	// Drop every @media block and every :root block by brace matching: the
	// breakpoints are viewport widths, and :root is where the px values are
	// defined in the first place.
	for _, prefix := range []string{"@media", ":root"} {
		for {
			at := strings.Index(clean, prefix)
			if at < 0 {
				break
			}
			open := strings.Index(clean[at:], "{")
			if open < 0 {
				break
			}
			open += at
			depth, end := 0, -1
			for i := open; i < len(clean); i++ {
				if clean[i] == '{' {
					depth++
				} else if clean[i] == '}' {
					depth--
					if depth == 0 {
						end = i
						break
					}
				}
			}
			if end < 0 {
				break
			}
			clean = clean[:at] + clean[end+1:]
		}
	}

	// A spacing property with a px value that is not a token.
	bare := regexp.MustCompile(`(?m)^\s*(margin|margin-top|margin-bottom|margin-left|margin-right|padding|padding-top|padding-bottom|padding-left|padding-right|gap|row-gap|column-gap)\s*:[^;]*[0-9]px`)
	for _, match := range bare.FindAllString(clean, -1) {
		offenders = append(offenders, strings.TrimSpace(match))
	}
	return offenders
}

// The three pages must not carry inline styles either: those are the other
// place a magic number hides.
func TestConsolePagesCarryNoInlineStyles(t *testing.T) {
	for _, name := range []string{"adapters.html", "plugins.html", "access.html"} {
		template := readTemplate(t, name)
		if strings.Contains(template, `style="`) {
			t.Fatalf("%s still carries an inline style; spacing belongs in the scale", name)
		}
	}
}
