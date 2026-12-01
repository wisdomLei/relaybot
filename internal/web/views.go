package web

import (
	"encoding/json"
	"strings"

	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
)

type commandView struct {
	Display string
	Root    string
	Tail    string
	Aliases string
	Owner   bool
	// TipLines is the hover help: usage, description, aliases, children and
	// scope. It is rendered as plain text into an attribute, never as HTML.
	TipLines []string
	// Estimated marks commands taken from the manifest's tool_groups because
	// the plugin has not started yet and no runtime descriptor is available.
	Estimated bool
}

type capabilityView struct {
	Name        string
	Label       string
	Description string
}

// navKey normalises a request path to the sidebar entry that should be
// highlighted. Plugin sub-pages (consoles, uploads) belong to "plugins", so a
// prefix match is correct only after the exact routes are handled first.
func navKey(path string) string {
	switch path {
	case "/", "":
		return "dashboard"
	case "/plugins":
		return "plugins"
	case "/messages":
		return "messages"
	case "/data":
		return "data"
	case "/permissions":
		return "permissions"
	case "/settings":
		return "settings"
	case "/devbridge":
		return "devbridge"
	}
	if strings.HasPrefix(path, "/plugins/") {
		return "plugins"
	}
	return ""
}

func commandViews(specs []domain.CommandSpec) []commandView {
	result := make([]commandView, 0, len(specs))
	for _, spec := range specs {
		path := spec.Path
		if len(path) == 0 {
			path = []domain.CommandStep{{Name: spec.Root, Aliases: spec.Aliases, Scope: spec.Scope}}
		}
		names := make([]string, 0, len(path))
		for _, step := range path {
			names = append(names, step.Name)
		}
		root := ""
		tail := ""
		if len(names) > 0 {
			root = "/" + names[0]
			if len(names) > 1 {
				tail = strings.Join(names[1:], " ")
			}
		}
		aliases := make([]string, 0, 4)
		for index, step := range path {
			for _, alias := range step.Aliases {
				parts := append([]string(nil), names[:index]...)
				parts = append(parts, alias)
				aliases = append(aliases, "/"+strings.Join(parts, " "))
			}
		}
		view := commandView{
			Display: "/" + strings.Join(names, " "),
			Root:    root,
			Tail:    tail,
			Aliases: strings.Join(aliases, " "),
			Owner:   spec.Scope == pluginabi.ScopeOwner,
		}
		var node pluginabi.Node
		if spec.SchemaJSON != "" && json.Unmarshal([]byte(spec.SchemaJSON), &node) == nil {
			view.TipLines = commandTipLines(view, node)
		} else {
			view.TipLines = commandTipLines(view, pluginabi.Node{Name: strings.Join(names, " ")})
		}
		result = append(result, view)
	}
	return result
}

func commandTipLines(view commandView, node pluginabi.Node) []string {
	usage := view.Display
	children := make([]string, 0, len(node.Children))
	for _, child := range node.Children {
		children = append(children, child.Name)
	}
	if len(children) > 0 {
		usage += " <" + strings.Join(children, "|") + ">"
	}
	for _, argument := range node.Arguments {
		usage += " " + commandArgumentUsage(argument)
	}
	lines := []string{"用法：" + usage}
	if help := strings.TrimSpace(node.Help); help != "" {
		lines = append(lines, "说明："+help)
	}
	if len(children) > 0 {
		lines = append(lines, "子命令："+strings.Join(children, ", "))
	}
	if view.Aliases != "" {
		lines = append(lines, "别名："+view.Aliases)
	}
	if view.Owner {
		lines = append(lines, "权限：仅管理员")
	} else {
		lines = append(lines, "权限：所有人")
	}
	if view.Estimated {
		lines = append(lines, "来源：插件清单，启用后以实际注册为准")
	}
	return lines
}

func commandArgumentUsage(argument pluginabi.Argument) string {
	name := argument.Name
	if argument.Positional {
		if argument.Repeated {
			name += "..."
		}
		if argument.Required {
			return "<" + name + ">"
		}
		return "[" + name + "]"
	}
	flag := "--" + name
	if argument.Short != "" {
		flag = "-" + argument.Short + "/" + flag
	}
	if argument.Repeated {
		flag += "..."
	}
	if argument.Required {
		return flag
	}
	return "[" + flag + "]"
}

// manifestCommandViews recovers command names from a plugin manifest's
// tool_groups. The runtime descriptor is authoritative, but a stopped builtin
// plugin has never reported one, and showing the declared command paths is far
// more useful than an empty card.
func manifestCommandViews(manifestJSON string) []commandView {
	var manifest domain.PluginManifest
	if err := json.Unmarshal([]byte(manifestJSON), &manifest); err != nil {
		return nil
	}
	seen := make(map[string]bool)
	result := make([]commandView, 0, 8)
	for _, group := range manifest.ToolGroups {
		for _, commandPath := range group.Commands {
			names := make([]string, 0, len(commandPath))
			for _, step := range commandPath {
				if name := strings.TrimSpace(strings.TrimPrefix(step, "/")); name != "" {
					names = append(names, name)
				}
			}
			if len(names) == 0 {
				continue
			}
			display := "/" + strings.Join(names, " ")
			if seen[display] {
				continue
			}
			seen[display] = true
			root := "/" + names[0]
			tail := ""
			if len(names) > 1 {
				tail = strings.Join(names[1:], " ")
			}
			view := commandView{Display: display, Root: root, Tail: tail, Estimated: true}
			view.TipLines = commandTipLines(view, pluginabi.Node{Name: strings.Join(names, " ")})
			result = append(result, view)
		}
	}
	return result
}

func pluginCapabilityViews(plugin domain.Plugin) []capabilityView {
	type descriptorCapability struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	var descriptor struct {
		Capabilities []descriptorCapability `json:"capabilities"`
	}
	_ = json.Unmarshal([]byte(plugin.DescriptorJSON), &descriptor)
	result := make([]capabilityView, 0, len(descriptor.Capabilities))
	seen := make(map[string]bool)
	for _, item := range descriptor.Capabilities {
		name := strings.ToLower(strings.TrimSpace(item.Name))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		result = append(result, capabilityView{
			Name: name, Label: capabilityLabel(name), Description: strings.TrimSpace(item.Description),
		})
	}
	if len(result) == 0 && strings.TrimSpace(plugin.ManifestJSON) != "" {
		var manifest domain.PluginManifest
		if json.Unmarshal([]byte(plugin.ManifestJSON), &manifest) == nil {
			for _, raw := range manifest.Capabilities {
				name := strings.ToLower(strings.TrimSpace(raw))
				if name == "" || seen[name] {
					continue
				}
				seen[name] = true
				result = append(result, capabilityView{Name: name, Label: capabilityLabel(name)})
			}
		}
	}
	return result
}

func capabilityLabel(name string) string {
	switch name {
	case domain.CapabilityKeyword:
		return "关键字"
	case domain.CapabilityAI:
		return "AI 决策"
	case domain.CapabilityAdmin:
		return "控制台"
	default:
		return name
	}
}
