package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// AcceptPluginStart reconciles a runner-started plugin's runtime manifest with
// the package the administrator installed. A start token proves only that the
// host launched this process; it does not prove the binary still declares the
// approved permissions, tools or settings. Every behaviour-affecting field must
// match the installed manifest or registration is rejected.
func (r *Runtime) AcceptPluginStart(manifest protocol.Manifest) error {
	if r.store == nil {
		return errors.New("宿主没有可用的安装记录，拒绝插件注册")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	item, found, err := r.store.PluginInstallation(ctx, manifest.ID)
	if err != nil {
		return fmt.Errorf("读取插件安装记录失败：%v", err)
	}
	if !found {
		return fmt.Errorf("插件 %q 没有安装记录", manifest.ID)
	}
	if len(item.Manifest) == 0 {
		return errors.New("安装记录缺少插件清单")
	}
	var approved protocol.Manifest
	if err := json.Unmarshal(item.Manifest, &approved); err != nil {
		return fmt.Errorf("安装记录里的插件清单无法解析：%v", err)
	}
	mismatch := manifestMismatch(approved, manifest)
	if mismatch == "" {
		return nil
	}
	r.logger.Warn("plugin manifest rejected",
		"plugin", manifest.ID, "installedVersion", item.Version, "reason", mismatch)
	if err := r.store.AddAudit(ctx, "plugin-runner", "plugin.manifest.reject", manifest.ID, mismatch); err != nil {
		r.logger.Warn("audit plugin manifest rejection", "plugin", manifest.ID, "error", err)
	}
	return fmt.Errorf("运行清单与安装清单不一致：%s", mismatch)
}

// manifestMismatch returns an empty string when the runtime manifest matches
// the approved one, or a short reason naming the first difference.
func manifestMismatch(approved, runtime protocol.Manifest) string {
	switch {
	case approved.Protocol != runtime.Protocol:
		return fieldDiff("protocol", approved.Protocol, runtime.Protocol)
	case approved.Kind != runtime.Kind:
		return fieldDiff("kind", string(approved.Kind), string(runtime.Kind))
	case approved.ID != runtime.ID:
		return fieldDiff("id", approved.ID, runtime.ID)
	case approved.Version != runtime.Version:
		return fieldDiff("version", approved.Version, runtime.Version)
	case approved.DisplayName != runtime.DisplayName:
		return fieldDiff("displayName", approved.DisplayName, runtime.DisplayName)
	case approved.Trigger != runtime.Trigger:
		return fieldDiff("trigger", approved.Trigger, runtime.Trigger)
	case !sameStringSet(approved.Permissions, runtime.Permissions):
		return fieldDiff("permissions", shortList(approved.Permissions), shortList(runtime.Permissions))
	case !sameStringSet(approved.Events, runtime.Events):
		return fieldDiff("events", shortList(approved.Events), shortList(runtime.Events))
	case !sameStringSet(approved.Keywords, runtime.Keywords):
		return fieldDiff("keywords", shortList(approved.Keywords), shortList(runtime.Keywords))
	case !sameStringSet(approved.WakeWords, runtime.WakeWords):
		return fieldDiff("wakeWords", shortList(approved.WakeWords), shortList(runtime.WakeWords))
	}

	for _, section := range []struct {
		name     string
		approved any
		runtime  any
	}{
		{"capabilities", approved.Capabilities, runtime.Capabilities},
		{"settings", settingsSchema(approved), settingsSchema(runtime)},
		{"access", approved.Access, runtime.Access},
		{"channels", sortedChannels(approved.Channels), sortedChannels(runtime.Channels)},
		{"commands", sortedCommands(approved.Commands), sortedCommands(runtime.Commands)},
		{"services", sortedServices(approved.Services), sortedServices(runtime.Services)},
		// Pages are compared as a set and a missing list is normalized to an
		// empty one on both sides: an installed package that declares pages must
		// not 409 a runtime manifest that omits them (and the other way round)
		// merely because nil and [] encode differently.
		{"pages", sortedPages(approved.Pages), sortedPages(runtime.Pages)},
		{"tools", sortedTools(approved.Tools), sortedTools(runtime.Tools)},
	} {
		same, err := sameJSON(section.approved, section.runtime)
		if err != nil {
			return section.name + " 无法比较"
		}
		if !same {
			return section.name + " 不一致"
		}
	}
	return ""
}

func fieldDiff(field, approved, runtime string) string {
	return fmt.Sprintf("%s 不一致（安装 %q，运行 %q）", field, truncate(approved), truncate(runtime))
}

func truncate(value string) string {
	const limit = 120
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "…"
}

// sameStringSet compares lists as sets; declaration order is not meaningful.
func sameStringSet(left, right []string) bool {
	normalize := func(values []string) []string {
		if len(values) == 0 {
			return nil
		}
		seen := make(map[string]bool, len(values))
		out := make([]string, 0, len(values))
		for _, value := range values {
			if seen[value] {
				continue
			}
			seen[value] = true
			out = append(out, value)
		}
		sort.Strings(out)
		return out
	}
	a, b := normalize(left), normalize(right)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func shortList(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	return "[" + strings.Join(values, ",") + "]"
}

func settingsSchema(manifest protocol.Manifest) any {
	if manifest.Settings == nil {
		return nil
	}
	return manifest.Settings.Schema
}

func sortedTools(tools []protocol.ToolDescriptor) []protocol.ToolDescriptor {
	out := append([]protocol.ToolDescriptor(nil), tools...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func sortedChannels(channels []protocol.ChannelDescriptor) []protocol.ChannelDescriptor {
	out := append([]protocol.ChannelDescriptor(nil), channels...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func sortedCommands(commands []protocol.CommandDescriptor) []protocol.CommandDescriptor {
	out := append([]protocol.CommandDescriptor(nil), commands...)
	for index := range out {
		if len(out[index].Aliases) > 1 {
			aliases := append([]string(nil), out[index].Aliases...)
			sort.Strings(aliases)
			out[index].Aliases = aliases
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// sortedPages returns a non-nil copy in page-id order. The non-nil part is
// what makes "no pages" compare equal on both sides of the manifest check.
func sortedPages(pages []protocol.PageDescriptor) []protocol.PageDescriptor {
	out := make([]protocol.PageDescriptor, 0, len(pages))
	out = append(out, pages...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func sortedServices(services []protocol.ServiceDescriptor) []protocol.ServiceDescriptor {
	out := append([]protocol.ServiceDescriptor(nil), services...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].URL < out[j].URL
	})
	return out
}

// sameJSON compares two values after a JSON round trip, which normalises map
// key order and the formatting inside raw JSON fields such as inputSchema.
func sameJSON(left, right any) (bool, error) {
	canonical := func(value any) (string, error) {
		if value == nil {
			return "null", nil
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return "", err
		}
		var generic any
		if err := json.Unmarshal(raw, &generic); err != nil {
			return "", err
		}
		normalized, err := json.Marshal(generic)
		if err != nil {
			return "", err
		}
		return string(normalized), nil
	}
	a, err := canonical(left)
	if err != nil {
		return false, err
	}
	b, err := canonical(right)
	if err != nil {
		return false, err
	}
	return a == b, nil
}
