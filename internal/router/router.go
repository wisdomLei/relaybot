package router

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
)

const ReservedHelp = "help"

// ReservedHost is the root of the host permission commands. Plugins may not
// register it, and the engine intercepts it before plugin routing.
const ReservedHost = "relaybot"

// HostRoots are every spelling that reaches the host command handler.
var HostRoots = []string{ReservedHost, "权限"}

// IsHostRoot reports whether a command token is a reserved host command root.
func IsHostRoot(token string) bool {
	token = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "/")))
	for _, root := range HostRoots {
		if token == strings.ToLower(root) {
			return true
		}
	}
	return false
}

type Kind string

const (
	KindIgnore  Kind = "ignore"
	KindCommand Kind = "command"
	KindKeyword Kind = "keyword"
	KindAI      Kind = "ai"
)

type Input struct {
	ConversationID string
	ChatType       string
	GroupID        string
	SenderID       string
	SenderName     string
	Body           string
	Mentioned      bool
	QuotedBot      bool
	NoMention      bool
	IsSelf         bool
	// LocalAdmin is true when the sender holds the group-local "admin" role.
	// It only unlocks owner-scoped plugin commands inside that group; it is not
	// a panel permission and does not bypass ACL.
	LocalAdmin bool
	// AdminPlugins is the set of plugins the sender administers in this group.
	// It unlocks owner-scoped commands of those plugins only.
	AdminPlugins map[string]bool
}

type Decision struct {
	Kind      Kind
	Text      string
	PluginID  string
	Keyword   string
	Arguments string
	Tokens    []string
	Command   string
	Scope     string
	Owner     bool
	Reason    string
	Addressed bool
	AITrigger bool
	// WakeName is the name that woke the bot at the start of the message. It is
	// empty when the wake came from a platform @, a quote, or private chat.
	WakeName   string
	UnknownCmd bool
}

type Engine struct {
	Plugins  []domain.PluginSpec
	BotNames []string
	// WakeNames are display names that may wake the bot when they start a
	// message. BotNames also feeds mention stripping and may contain the
	// account wxid, which must never be treated as a spoken name.
	WakeNames []string
	OwnerIDs  map[string]bool
	// Policies holds the effective per-plugin policy for the current group.
	// A missing entry means enabled with mention=inherit.
	Policies map[string]domain.PluginGroupPolicy
}

func (e *Engine) Resolve(input Input) Decision {
	if input.IsSelf {
		return Decision{Kind: KindIgnore, Reason: "self_message"}
	}
	body := strings.TrimSpace(input.Body)
	if body == "" {
		return Decision{Kind: KindIgnore, Reason: "empty"}
	}
	body = StripGroupMemberPrefix(body, input.SenderName)
	// Only a platform-confirmed mention is stripped. A typed "@机器人" without
	// a matching Remind entry is ordinary text and must not unlock name-based
	// wake-up (it is trivially forgeable).
	if input.Mentioned {
		body = StripLeadingBotMention(body, e.BotNames)
	}
	if body == "" {
		return Decision{Kind: KindIgnore, Reason: "empty_after_mention"}
	}
	addressed := isAddressed(input)
	aiTrigger := isAITriggered(input, body, addressed, e.WakeNames)

	if tokens, ok := SlashTokens(body); ok {
		if len(tokens) == 0 {
			return Decision{
				Kind: KindCommand, Command: ReservedHelp, Tokens: tokens,
				Addressed: addressed, AITrigger: aiTrigger,
			}
		}
		command := strings.ToLower(strings.TrimSpace(tokens[0]))
		if command == ReservedHelp {
			return Decision{
				Kind: KindCommand, Command: command, Tokens: tokens,
				Addressed: addressed, AITrigger: aiTrigger,
			}
		}
		if IsHostRoot(command) {
			// The engine handles this before the router; the guard stays so a
			// plugin can never observe a host command if dispatch order changes.
			return Decision{
				Kind: KindCommand, Command: ReservedHost, Tokens: tokens,
				Addressed: addressed, AITrigger: aiTrigger, Reason: "host_command",
			}
		}
		if spec, matched, owner, scope := matchCommand(e.Plugins, tokens); matched {
			if e.disabled(spec.ID, input) {
				return Decision{
					Kind: KindIgnore, PluginID: spec.ID,
					Addressed: addressed, AITrigger: aiTrigger,
					Reason: "plugin_disabled_in_group",
				}
			}
			if owner && !e.OwnerIDs[input.SenderID] && !input.LocalAdmin && !input.AdminPlugins[spec.ID] {
				return Decision{
					Kind: KindCommand, PluginID: spec.ID, Command: command,
					Tokens: tokens, Scope: scope, Owner: true,
					Addressed: addressed, AITrigger: aiTrigger,
					Reason: "owner_required",
				}
			}
			return Decision{
				Kind: KindCommand, PluginID: spec.ID, Command: command,
				Tokens: tokens, Scope: scope, Owner: owner,
				Addressed: addressed, AITrigger: aiTrigger,
			}
		}
		return Decision{
			Kind: KindCommand, Command: command, Tokens: tokens,
			UnknownCmd: true, Addressed: addressed, AITrigger: aiTrigger,
			Reason: "unknown_command",
		}
	}

	if spec, keyword, arguments, matched := matchKeyword(e.Plugins, body); matched {
		// A disabled plugin is reported explicitly so "看看消息页为什么没反应"
		// does not look like a missing keyword.
		if e.disabled(spec.ID, input) {
			return Decision{
				Kind: KindIgnore, PluginID: spec.ID,
				Addressed: addressed, AITrigger: aiTrigger,
				Reason: "plugin_disabled_in_group",
			}
		}
		if e.keywordAllowed(spec.ID, input, addressed) {
			return Decision{
				Kind: KindKeyword, PluginID: spec.ID, Keyword: keyword,
				Arguments: arguments, Addressed: addressed, AITrigger: aiTrigger,
			}
		}
	}
	if aiTrigger {
		wakeName := ""
		if !addressed {
			wakeName = firstMatchingName(body, e.WakeNames)
		}
		return Decision{
			Kind: KindAI, Addressed: addressed, AITrigger: true, WakeName: wakeName,
		}
	}
	if input.ChatType == domain.ChatGroup && !addressed && !input.NoMention {
		return Decision{
			Kind: KindIgnore, Addressed: false, AITrigger: false,
			Reason: "mention_required",
		}
	}
	return Decision{
		Kind: KindIgnore, Addressed: addressed, AITrigger: false,
		Reason: "no_route",
	}
}

// policy returns the effective policy for a plugin. No row means the legacy
// behaviour: enabled, mention=inherit.
func (e *Engine) policy(pluginID string) domain.PluginGroupPolicy {
	if policy, ok := e.Policies[pluginID]; ok {
		return policy
	}
	return domain.PluginGroupPolicy{PluginID: pluginID, Enabled: true, Mention: domain.MentionInherit}
}

// disabled reports whether the plugin's global switch (or a group exception)
// turned it off for this conversation. In private chats only the plugin-wide
// default row applies, so the global switch is effective everywhere.
func (e *Engine) disabled(pluginID string, input Input) bool {
	return !e.policy(pluginID).Enabled
}

// keywordAllowed applies the plugin's mention policy before a keyword can
// route. require overrides a conversation-wide no-mention setting; never
// skips the @ requirement entirely.
func (e *Engine) keywordAllowed(pluginID string, input Input, addressed bool) bool {
	if e.disabled(pluginID, input) {
		return false
	}
	if input.ChatType != domain.ChatGroup {
		return true
	}
	switch e.policy(pluginID).Mention {
	case domain.MentionRequire:
		return addressed
	case domain.MentionNever:
		return true
	default:
		return addressed || input.NoMention
	}
}

func isAddressed(input Input) bool {
	if input.ChatType != domain.ChatGroup {
		return true
	}
	// Mentioned is derived from Core's Remind wxids; QuotedBot comes from the
	// quoted message's sender wxid. Text is not evidence of a mention.
	return input.Mentioned || input.QuotedBot
}

// StripLeadingBotMention removes one or more leading @bot tokens. Group
// messages commonly prefix a member name first, then the bot mention.
func StripLeadingBotMention(body string, botNames []string) string {
	body = strings.TrimSpace(body)
	for {
		changed := false
		for _, raw := range botNames {
			name := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
			if name == "" {
				continue
			}
			candidate := "@" + name
			if !strings.HasPrefix(body, candidate) {
				continue
			}
			rest := body[len(candidate):]
			if rest != "" {
				first, _ := utf8.DecodeRuneInString(rest)
				if !unicode.IsSpace(first) && first != '\u2005' {
					continue
				}
			}
			body = strings.TrimSpace(rest)
			changed = true
			break
		}
		if !changed {
			return body
		}
	}
}

// StripLeadingMentions removes "@name" words from the front of a message. It
// lets a command that starts by @-ing members ("@张三 @机器人 /relaybot …") reach
// the slash parser without changing what the mentions mean.
func StripLeadingMentions(body string) string {
	body = strings.TrimSpace(body)
	for strings.HasPrefix(body, "@") {
		index := strings.IndexFunc(body, func(r rune) bool {
			return unicode.IsSpace(r) || r == ' '
		})
		if index < 0 {
			return body
		}
		rest := strings.TrimSpace(body[index:])
		if rest == "" || rest == body {
			return body
		}
		body = rest
	}
	return body
}

func isAITriggered(input Input, body string, addressed bool, wakeNames []string) bool {
	if input.ChatType != domain.ChatGroup {
		return true
	}
	if addressed {
		return true
	}
	// Names only wake the bot at the start of the message, after group and
	// mention prefixes were stripped. Mid-sentence names are ordinary text.
	return startsWithAnyName(body, wakeNames)
}

// startsWithAnyName reports whether body begins with one of the names.
func startsWithAnyName(body string, names []string) bool {
	return firstMatchingName(body, names) != ""
}

// firstMatchingName returns the name that begins the message, or "". CJK names
// may run straight into the content ("小助手你好"); names ending in an ASCII
// letter or digit require a boundary so "helper" cannot wake "helperbot".
func firstMatchingName(body string, names []string) string {
	body = strings.TrimSpace(body)
	for _, raw := range names {
		name := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
		if name == "" || len(body) < len(name) {
			continue
		}
		if !strings.EqualFold(body[:len(name)], name) {
			continue
		}
		rest := body[len(name):]
		if rest == "" {
			return name
		}
		first, _ := utf8.DecodeRuneInString(rest)
		last, _ := utf8.DecodeLastRuneInString(name)
		if isASCIIWord(last) && isASCIIWord(first) {
			continue
		}
		return name
	}
	return ""
}

func isASCIIWord(character rune) bool {
	return character >= '0' && character <= '9' ||
		character >= 'a' && character <= 'z' ||
		character >= 'A' && character <= 'Z'
}

func StripGroupMemberPrefix(body, senderName string) string {
	body = strings.TrimSpace(body)
	senderName = strings.TrimSpace(strings.TrimPrefix(senderName, "@"))
	if senderName == "" || !strings.HasPrefix(body, "@") {
		return body
	}
	candidate := "@" + senderName
	if !strings.HasPrefix(body, candidate) {
		return body
	}
	rest := strings.TrimPrefix(body, candidate)
	if rest != "" {
		first, _ := utf8.DecodeRuneInString(rest)
		if !unicode.IsSpace(first) && first != '\u2005' && first != ':' && first != '：' {
			return body
		}
		rest = strings.TrimSpace(strings.TrimPrefix(rest, string(first)))
	}
	return rest
}

func KeywordMatch(text, keyword string) (string, bool) {
	text = strings.TrimSpace(text)
	keyword = strings.TrimSpace(keyword)
	if keyword == "" || !strings.HasPrefix(text, keyword) {
		return "", false
	}
	rest := text[len(keyword):]
	if rest == "" {
		return "", true
	}
	first, _ := utf8.DecodeRuneInString(rest)
	if !unicode.IsSpace(first) && !isBoundaryPunctuation(first) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimLeftFunc(rest, func(value rune) bool {
		return unicode.IsSpace(value) || isBoundaryPunctuation(value)
	})), true
}

func isBoundaryPunctuation(value rune) bool {
	switch value {
	case ',', '.', ':', ';', '!', '?', '，', '。', '：', '；', '！', '？', '、':
		return true
	default:
		return false
	}
}

func SlashTokens(body string) ([]string, bool) {
	body = strings.TrimSpace(body)
	if !strings.HasPrefix(body, "/") && !strings.HasPrefix(body, "／") {
		return nil, false
	}
	body = strings.TrimPrefix(strings.TrimPrefix(body, "/"), "／")
	tokens, err := pluginabi.Lex(body)
	if err != nil {
		return nil, true
	}
	if len(tokens) == 0 {
		return nil, true
	}
	tokens[0] = strings.TrimSpace(tokens[0])
	return tokens, true
}

func matchCommand(plugins []domain.PluginSpec, tokens []string) (domain.PluginSpec, bool, bool, string) {
	if len(tokens) == 0 {
		return domain.PluginSpec{}, false, false, ""
	}
	ordered := SortedPlugins(plugins)
	for _, plugin := range ordered {
		bestOwner := false
		bestDepth := 0
		for _, commandSpec := range plugin.Commands {
			path := commandSpec.Path
			if len(path) == 0 {
				path = []domain.CommandStep{{Name: commandSpec.Root, Aliases: commandSpec.Aliases, Scope: commandSpec.Scope}}
			}
			if !commandTokenMatches(path[0], tokens[0]) {
				continue
			}
			owner := path[0].Scope == pluginabi.ScopeOwner
			index := 1
			for index < len(tokens) && index < len(path) {
				if !commandTokenMatches(path[index], tokens[index]) || strings.HasPrefix(tokens[index], "-") {
					break
				}
				owner = owner || path[index].Scope == pluginabi.ScopeOwner
				index++
			}
			if index > bestDepth {
				bestOwner, bestDepth = owner, index
			}
		}
		if bestDepth > 0 {
			scope := "user"
			if bestOwner {
				scope = "owner"
			}
			return plugin, true, bestOwner, scope
		}
	}
	return domain.PluginSpec{}, false, false, ""
}

func commandTokenMatches(step domain.CommandStep, token string) bool {
	token = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(token), "/"))
	for _, candidate := range append([]string{step.Name}, step.Aliases...) {
		if strings.ToLower(strings.TrimPrefix(strings.TrimSpace(candidate), "/")) == token {
			return true
		}
	}
	return false
}

func matchKeyword(plugins []domain.PluginSpec, body string) (domain.PluginSpec, string, string, bool) {
	ordered := SortedPlugins(plugins)
	for _, plugin := range ordered {
		for _, keyword := range plugin.Keywords {
			candidates := append([]string{keyword.Keyword}, SplitAliases(keyword.Alias)...)
			for _, candidate := range candidates {
				if arguments, matched := KeywordMatch(body, candidate); matched {
					return plugin, candidate, arguments, true
				}
			}
		}
	}
	return domain.PluginSpec{}, "", "", false
}

func SplitAliases(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		switch r {
		case ',', '，', '、', '|', ';', '；':
			return true
		default:
			return false
		}
	})
}

func SortedPlugins(plugins []domain.PluginSpec) []domain.PluginSpec {
	result := append([]domain.PluginSpec(nil), plugins...)
	sort.SliceStable(result, func(left, right int) bool {
		if result[left].SortOrder != result[right].SortOrder {
			return result[left].SortOrder < result[right].SortOrder
		}
		return result[left].ID < result[right].ID
	})
	return result
}

func CheckCommandConflicts(plugins []domain.PluginSpec) []string {
	type declaredPath struct {
		pluginID string
		display  string
	}
	byPlugin := make(map[string]map[string]declaredPath)
	var order []string
	var conflicts []string
	seenConflict := make(map[string]bool)

	addConflict := func(message string) {
		if !seenConflict[message] {
			seenConflict[message] = true
			conflicts = append(conflicts, message)
		}
	}

	for _, plugin := range SortedPlugins(plugins) {
		for _, command := range plugin.Commands {
			path := command.Path
			if len(path) == 0 {
				path = []domain.CommandStep{{Name: command.Root, Aliases: command.Aliases}}
			}
			variants := [][]string{{}}
			for stepIndex, step := range path {
				var tokens []string
				seenToken := make(map[string]bool)
				for _, raw := range append([]string{step.Name}, step.Aliases...) {
					name := normalizeCommandToken(raw)
					if name == "" {
						continue
					}
					if name == ReservedHelp {
						addConflict("help 是保留命令")
						continue
					}
					if stepIndex == 0 && IsHostRoot(name) {
						addConflict("relaybot 是宿主保留命令（别名 /权限）")
						continue
					}
					if !seenToken[name] {
						seenToken[name] = true
						tokens = append(tokens, name)
					}
				}
				if len(tokens) == 0 {
					variants = nil
					break
				}
				next := make([][]string, 0, len(variants)*len(tokens))
				for _, prefix := range variants {
					for _, token := range tokens {
						combined := append(append([]string(nil), prefix...), token)
						next = append(next, combined)
					}
				}
				variants = next
			}
			if len(variants) == 0 {
				continue
			}
			if byPlugin[plugin.ID] == nil {
				byPlugin[plugin.ID] = make(map[string]declaredPath)
				order = append(order, plugin.ID)
			}
			for _, variant := range variants {
				key := strings.Join(variant, " ")
				if _, exists := byPlugin[plugin.ID][key]; !exists {
					byPlugin[plugin.ID][key] = declaredPath{
						pluginID: plugin.ID,
						display:  strings.Join(variant, "/"),
					}
				}
			}
		}
	}

	for leftIndex := 0; leftIndex < len(order); leftIndex++ {
		leftPlugin := order[leftIndex]
		for rightIndex := leftIndex + 1; rightIndex < len(order); rightIndex++ {
			rightPlugin := order[rightIndex]
			for leftKey, left := range byPlugin[leftPlugin] {
				for rightKey, right := range byPlugin[rightPlugin] {
					if !commandPathsPrefix(leftKey, rightKey) {
						continue
					}
					addConflict(fmt.Sprintf(
						"命令 /%s（%s）与 /%s（%s）跨插件路径前缀冲突",
						left.display, left.pluginID, right.display, right.pluginID))
				}
			}
		}
	}
	return conflicts
}

func normalizeCommandToken(raw string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "/")))
}

func commandPathsPrefix(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	if left == right {
		return true
	}
	return strings.HasPrefix(left, right+" ") || strings.HasPrefix(right, left+" ")
}

func TrimContext(messages []domain.ContextMessage, maxMessages, maxBytes int) []domain.ContextMessage {
	if maxMessages <= 0 {
		maxMessages = 100
	}
	if maxBytes <= 0 {
		maxBytes = 200 << 10
	}
	if len(messages) > maxMessages {
		messages = messages[len(messages)-maxMessages:]
	}
	total := 0
	start := len(messages)
	for start > 0 {
		size := len(messages[start-1].SenderID) + len(messages[start-1].SenderName) +
			len(messages[start-1].Text) + len(messages[start-1].Direction) + 96
		if total+size > maxBytes {
			break
		}
		total += size
		start--
	}
	return append([]domain.ContextMessage(nil), messages[start:]...)
}

func HelpText(plugins []domain.PluginSpec) string {
	lines := []string{"可用命令：", "/help - 显示帮助"}
	for _, plugin := range SortedPlugins(plugins) {
		seen := make(map[string]bool)
		for _, command := range plugin.Commands {
			if seen[command.Root] {
				continue
			}
			seen[command.Root] = true
			names := append([]string{"/" + command.Root}, prefixAll(command.Aliases, "/")...)
			lines = append(lines, strings.Join(names, " | ")+" - "+plugin.Name)
		}
	}
	return strings.Join(lines, "\n")
}

// HelpTextForRoom hides commands of plugins that the group policy switched
// off. groupID is empty in private chats, where group policies do not apply.
func HelpTextForRoom(plugins []domain.PluginSpec, policies map[string]domain.PluginGroupPolicy, groupID string) string {
	if groupID == "" {
		return HelpText(plugins)
	}
	filtered := make([]domain.PluginSpec, 0, len(plugins))
	for _, plugin := range plugins {
		if policy, ok := policies[plugin.ID]; ok && !policy.Enabled {
			continue
		}
		filtered = append(filtered, plugin)
	}
	return HelpText(filtered)
}

func prefixAll(values []string, prefix string) []string {
	result := make([]string, len(values))
	for index, value := range values {
		result[index] = prefix + value
	}
	return result
}
