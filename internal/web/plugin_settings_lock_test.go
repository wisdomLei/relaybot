package web

import (
	"regexp"
	"strings"
	"testing"
)

// Saving a complex settings form disables its flat controls while the request
// is in flight. save.js follows the 303 inside fetch and never reloads the
// page, so the form is not re-rendered and nothing used to un-disable them:
// after one save every field stayed dead until a manual refresh. The script
// must mark exactly the controls it disabled and restore them when the save
// settles, with a timer and pageshow as fallbacks for a request that never
// reports back.
func TestPluginSettingsFormUnlocksAfterSave(t *testing.T) {
	script := readAsset(t, "plugins.js")

	for _, want := range []string{
		// Only the controls this script disabled carry the marker, so a
		// template-disabled control is never enabled by the restore.
		`setAttribute("data-settings-locked", "1")`,
		`querySelectorAll("[data-settings-locked]")`,
		`removeAttribute("data-settings-locked")`,
		`control.disabled = false`,
		// save.js reports the ended save on the document, with the form.
		`document.addEventListener("relaybot:save"`,
		`event.detail.form === form`,
		// Fallbacks: a fetch that never completes dispatches nothing, and a
		// bfcache restore brings the locked DOM back without a submit.
		`window.setTimeout`,
		`window.addEventListener("pageshow"`,
		`function unlockSettingsFields(form)`,
		`function lockSettingsFields(form)`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("plugins.js missing %q", want)
		}
	}

	// The timeout must sit in the 8-10 second band the task asked for.
	timer := regexp.MustCompile(`SETTINGS_UNLOCK_MS\s*=\s*(\d+)`)
	match := timer.FindStringSubmatch(script)
	if match == nil || match[1] != "9000" {
		t.Fatalf("settings unlock timer = %v, want SETTINGS_UNLOCK_MS = 9000", match)
	}

	// The bug's shape: a disable loop with no marker and no restore. The new
	// lock only disables behind the marker, so this pattern must be gone.
	legacy := regexp.MustCompile(`(?s)function \(control\) \{\s*control\.disabled = true;\s*\}`)
	if legacy.MatchString(script) {
		t.Fatal("plugins.js still disables settings fields without marking them for restore")
	}
}

// A control the template rendered disabled must not be enabled by the restore:
// the marker, not the field name, decides.
func TestPluginSettingsLockOnlyMarksControlsItDisabled(t *testing.T) {
	script := readAsset(t, "plugins.js")
	lock := regexp.MustCompile(`(?s)function lockSettingsFields\(form\) \{.*?\n  \}`)
	body := lock.FindString(script)
	if body == "" {
		t.Fatal("plugins.js has no lockSettingsFields function")
	}
	if !strings.Contains(body, "if (control.disabled) {") {
		t.Fatal("lockSettingsFields disables controls that were already disabled, so the restore would enable them")
	}
	if !strings.Contains(body, `control.setAttribute("data-settings-locked", "1")`) {
		t.Fatal("lockSettingsFields does not mark the controls it disabled")
	}
}

// The submit path must lock on every submit, after the JSON document has been
// copied, so a second save after a restore behaves exactly like the first.
func TestPluginSettingsSubmitLocksEveryTime(t *testing.T) {
	script := readAsset(t, "plugins.js")
	submit := regexp.MustCompile(`(?s)form\.addEventListener\("submit", function \(event\) \{.*?\n    \}\);`)
	body := submit.FindString(script)
	if body == "" {
		t.Fatal("plugins.js has no settings submit listener")
	}
	if !strings.Contains(body, "lockSettingsFields(form);") {
		t.Fatal("the settings submit listener does not lock the flat controls")
	}
	if !strings.Contains(body, "setFlatError(form, \"\");") {
		t.Fatal("the settings submit listener lost its error reset")
	}
}
