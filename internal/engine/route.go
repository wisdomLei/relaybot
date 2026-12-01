package engine

import (
	"context"
	"encoding/json"
	"relaybot/channel"
	"relaybot/internal/domain"
	"relaybot/internal/hostcmd"
	"relaybot/internal/perm"
	"relaybot/internal/pluginabi"
	"relaybot/internal/router"
	"relaybot/internal/security"
	"relaybot/internal/store"
	"strings"
)

func (e *Engine) route(ctx context.Context, incoming Inbound, ingested ingestedMessage) error {
	account := ingested.account
	message := ingested.message
	id := ingested.id
	conversationID := ingested.conversationID
	// System notices are persisted for context but never routed. A frame with
	// no readable text is stored too, but cannot wake a plugin by itself.
	switch incoming.MessageType {
	case "10000", "10002", "37", "50":
		return e.store.MarkIgnored(ctx, id, "system_message")
	}
	if strings.TrimSpace(incoming.Body) == "" {
		return e.store.MarkIgnored(ctx, id, "media_only")
	}
	noMention, _ := e.store.ConversationNoMention(ctx, incoming.RoomID)
	botNames := e.botNames(ctx, account)
	wakeNames := e.wakeNames(ctx, account)

	// Host permission commands run before plugin policy and ACL: a group whose
	// plugins were switched off must still be repairable by its administrators.
	if text, handled := e.hostCommand(ctx, incoming, botNames, account); handled {
		return e.replyHostCommand(ctx, id, incoming, text)
	}

	policies, err := e.store.EffectivePluginPolicies(ctx, incoming.RoomID)
	if err != nil {
		e.logger.Warn("load plugin policies", "error", err)
		policies = nil
	}
	identity := e.identity(ctx, incoming)
	localAdmin := incoming.RoomID != "" && identity.GroupAdmin(incoming.RoomID)
	adminPlugins := make(map[string]bool)
	if incoming.RoomID != "" {
		for plugin := range identity.Plugins[incoming.RoomID] {
			adminPlugins[plugin] = true
		}
	}
	specs, err := e.store.ListKeywordPlugins(ctx)
	if err != nil {
		return err
	}
	if provider, ok := e.plugins.(RemoteSpecProvider); ok {
		specs = mergePluginSpecs(specs, provider.RemoteSpecs())
	}
	owners := e.ownerIDs(ctx)
	admins := e.adminIDs(ctx)
	// Global admins are trusted operators: they may run owner-scoped plugin
	// commands and bypass ACL, the same as an owner. Only the host-level
	// actions (global toggle, owner/admin roster) stay owner-only.
	globalOperator := owners[incoming.SenderID] || admins[incoming.SenderID]
	routerOwners := make(map[string]bool, len(owners)+len(admins))
	for id := range owners {
		routerOwners[id] = true
	}
	for id := range admins {
		routerOwners[id] = true
	}
	resolver := router.Engine{
		Plugins:   specs,
		BotNames:  botNames,
		WakeNames: wakeNames,
		OwnerIDs:  routerOwners,
		Policies:  policies,
	}
	decision := resolver.Resolve(router.Input{
		ConversationID: conversationID,
		ChatType:       incoming.ChatType,
		GroupID:        incoming.RoomID,
		SenderID:       incoming.SenderID,
		SenderName:     incoming.SenderName,
		Body:           incoming.Body,
		Mentioned:      message.Mentioned,
		QuotedBot:      message.QuotedBot,
		NoMention:      noMention,
		LocalAdmin:     localAdmin,
		AdminPlugins:   adminPlugins,
	})
	// Group admins may run owner-scoped commands inside their group; plugin
	// admins only for their own plugin; neither inherits the owner's ACL bypass.
	commandOwner := globalOperator || localAdmin
	if decision.PluginID != "" && adminPlugins[decision.PluginID] {
		commandOwner = true
	}
	switch decision.Kind {
	case router.KindIgnore:
		return e.store.MarkIgnored(ctx, id, decision.Reason)
	case router.KindCommand:
		return e.handleCommand(ctx, id, incoming, account, decision, specs, policies, commandOwner, globalOperator)
	case router.KindKeyword:
		return e.handleKeyword(ctx, id, incoming, account, decision, globalOperator, noMention)
	case router.KindAI:
		// The assistant is a plugin in RelayBot. Until one is installed the
		// router's assistant decision is recorded, not answered.
		return e.store.MarkIgnored(ctx, id, "assistant_not_installed")
	default:
		return e.store.MarkIgnored(ctx, id, "no_route")
	}
}

// hostCommand recognises a /relaybot message and returns the reply text.
func (e *Engine) hostCommand(ctx context.Context, incoming Inbound, botNames []string, account channel.Account) (string, bool) {
	body := strings.TrimSpace(incoming.Body)
	body = router.StripGroupMemberPrefix(body, incoming.SenderName)
	body = router.StripLeadingBotMention(body, botNames)
	// A command may begin with @-ing the members it targets, so the slash can
	// sit behind those mentions.
	body = router.StripLeadingMentions(body)
	tokens, ok := router.SlashTokens(body)
	if !ok || len(tokens) == 0 || !router.IsHostRoot(tokens[0]) {
		return "", false
	}
	return e.host.Handle(ctx, hostcmd.Request{
		UserID:     incoming.SenderID,
		GroupID:    incoming.RoomID,
		ChatType:   incoming.ChatType,
		Tokens:     tokens,
		SenderName: incoming.SenderName,
		// Core's mention list is authoritative and cannot be faked by text;
		// member-taking commands act on every entry.
		Mentions: incoming.Remind,
		BotID:    e.scopedIdentity(incoming.ChannelID, account.ID),
	}), true
}

func (e *Engine) replyHostCommand(ctx context.Context, messageID int64, incoming Inbound, text string) error {
	_ = e.store.SetSendResult(ctx, messageID, "host_command")
	if strings.TrimSpace(text) == "" {
		return e.store.MarkIgnored(ctx, messageID, "host_command_empty")
	}
	return e.reply(ctx, messageID, incoming, text)
}

func (e *Engine) identity(ctx context.Context, incoming Inbound) perm.Identity {
	identity := perm.Identity{
		UserID: incoming.SenderID, GroupID: incoming.RoomID,
		Groups: make(map[string]bool), Plugins: make(map[string]map[string]bool),
	}
	if e.perms == nil {
		return identity
	}
	resolved, err := e.perms.Resolve(ctx, incoming.SenderID, incoming.RoomID)
	if err != nil {
		e.logger.Warn("resolve permissions", "error", err, "sender", incoming.SenderID)
		return identity
	}
	return resolved
}

func (e *Engine) handleCommand(ctx context.Context, messageID int64, incoming Inbound, account channel.Account, decision router.Decision, specs []domain.PluginSpec, policies map[string]domain.PluginGroupPolicy, commandOwner, globalOwner bool) error {
	target := targetFor(incoming)
	help := router.HelpTextForRoom(specs, policies, incoming.RoomID)
	if decision.UnknownCmd {
		return e.reply(ctx, messageID, incoming, e.helpWithHost(ctx, incoming, help))
	}
	if decision.Owner && !commandOwner {
		return e.reply(ctx, messageID, incoming, "这个命令需要管理员权限。")
	}
	if decision.Command == router.ReservedHelp {
		return e.reply(ctx, messageID, incoming, e.helpWithHost(ctx, incoming, help))
	}
	if decision.PluginID == "" {
		return e.store.MarkIgnored(ctx, messageID, decision.Reason)
	}
	if !e.allowed(ctx, decision.PluginID, incoming, globalOwner) {
		return e.store.MarkIgnored(ctx, messageID, "acl_denied")
	}
	invocation := buildInvocation(incoming, account, decision.Tokens, commandOwner)
	if armer, ok := e.plugins.(QuoteArmer); ok {
		// The gate is keyed by plugin and conversation, so serialize the
		// arm/call/clear sequence to keep concurrent commands from quoting
		// each other's trigger message.
		unlockQuote := e.locks.lock("quote:" + decision.PluginID + "\x00" + target.ID)
		defer unlockQuote()
		armer.ArmQuote(decision.PluginID, target.ID, quoteMessage(incoming))
		defer armer.ClearQuote(decision.PluginID, target.ID)
	}
	if err := e.plugins.CallCommand(ctx, decision.PluginID, invocation); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "owner") && !commandOwner {
			return e.reply(ctx, messageID, incoming, "这个命令需要管理员权限。")
		}
		_ = e.store.SetSendResult(ctx, messageID, "error: "+publicError(err))
		return err
	}
	_ = e.store.SetSendResult(ctx, messageID, "command: "+decision.PluginID)
	return nil
}

// helpWithHost appends the role-filtered host command section to /help.
func (e *Engine) helpWithHost(ctx context.Context, incoming Inbound, pluginHelp string) string {
	if e.host == nil {
		return pluginHelp
	}
	section := e.host.Help(ctx, incoming.SenderID, incoming.RoomID)
	if strings.TrimSpace(section) == "" {
		return pluginHelp
	}
	if strings.TrimSpace(pluginHelp) == "" {
		return section
	}
	return pluginHelp + "\n\n" + section
}

func (e *Engine) handleKeyword(ctx context.Context, messageID int64, incoming Inbound, account channel.Account, decision router.Decision, owner, noMention bool) error {
	if !e.allowed(ctx, decision.PluginID, incoming, owner) {
		return e.store.MarkIgnored(ctx, messageID, "acl_denied")
	}
	contextMessages, err := e.store.RecentContext(ctx, conversationID(incoming), 100)
	if err != nil {
		return err
	}
	contextMessages = router.TrimContext(contextMessages, 100, 200<<10)
	trace, _ := security.RandomToken(12)
	request := domain.KeywordRequest{
		Version:      "1",
		TraceID:      trace,
		PluginID:     decision.PluginID,
		Keyword:      decision.Keyword,
		Arguments:    decision.Arguments,
		Conversation: conversationView(incoming, noMention),
		Sender:       domain.Sender{ID: incoming.SenderID, Name: e.senderDisplayName(ctx, incoming)},
		Message:      messageView(incoming, account),
		Context:      contextMessages,
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return err
	}
	result, err := e.plugins.Call(ctx, decision.PluginID, pluginabi.CapabilityRequest{
		Name: domain.CapabilityKeyword, ContentType: "application/json", Payload: payload,
	})
	if err != nil {
		_ = e.store.SetSendResult(ctx, messageID, "error: "+publicError(err))
		return nil
	}
	return e.applyDecision(ctx, messageID, incoming, result.Payload, decision.PluginID)
}

// applyDecision turns a plugin's reply decision into at most one outbound
// message. It is the single place a plugin can make the bot speak.
func (e *Engine) applyDecision(ctx context.Context, messageID int64, incoming Inbound, payload []byte, pluginID string) error {
	if len(strings.TrimSpace(string(payload))) == 0 {
		return e.store.MarkIgnored(ctx, messageID, "plugin_silent")
	}
	var decision domain.Decision
	if err := json.Unmarshal(payload, &decision); err != nil {
		_ = e.store.SetSendResult(ctx, messageID, "error: invalid decision")
		return nil
	}
	// Keep an older plugin from exposing the decision envelope as chat text.
	decision.Text = stripProtocolEnvelope(decision.Text)
	for index := range decision.Parts {
		if strings.EqualFold(strings.TrimSpace(decision.Parts[index].Type), "text") {
			decision.Parts[index].Text = stripProtocolEnvelope(decision.Parts[index].Text)
		}
	}
	switch strings.ToLower(strings.TrimSpace(decision.Action)) {
	case "reply":
		if len(decision.Parts) > 0 {
			_, err := e.sendParts(ctx, messageID, incoming, decision)
			return err
		}
		text := strings.TrimSpace(decision.Text)
		if text == "" {
			return e.store.MarkIgnored(ctx, messageID, "plugin_silent")
		}
		_, err := e.sendReply(ctx, messageID, incoming, text, decision.Mentions, decision.Quote)
		return err
	case "silent", "":
		return e.store.MarkIgnored(ctx, messageID, "plugin_silent")
	default:
		_ = e.store.SetSendResult(ctx, messageID, "error: unsupported action")
		_ = e.store.AddError(ctx, "plugin:"+pluginID, "plugin returned an unsupported action", decision.Action)
		return nil
	}
}

func (e *Engine) allowed(ctx context.Context, pluginID string, incoming Inbound, owner bool) bool {
	if owner {
		return true
	}
	rules, err := e.store.ACLRules(ctx, pluginID)
	if err != nil {
		return false
	}
	roles, err := e.store.Roles(ctx, incoming.RoomID, incoming.SenderID)
	if err != nil {
		return false
	}
	return store.AclAllows(rules, roles, incoming.ChatType, incoming.RoomID, incoming.SenderID)
}

func (e *Engine) ownerIDs(ctx context.Context) map[string]bool {
	result := make(map[string]bool)
	for _, item := range strings.FieldsFunc(e.setting(ctx, "owner_ids", ""), func(r rune) bool {
		return r == ',' || r == '，' || r == ' ' || r == '\n' || r == ';'
	}) {
		item = strings.TrimSpace(item)
		if item != "" {
			result[item] = true
		}
	}
	if single := strings.TrimSpace(e.setting(ctx, "owner_wxid", "")); single != "" {
		result[single] = true
	}
	return result
}

func (e *Engine) adminIDs(ctx context.Context) map[string]bool {
	return perm.ParseIDs(e.setting(ctx, "admin_ids", ""))
}

func (e *Engine) botNames(ctx context.Context, account channel.Account) []string {
	var result []string
	for _, item := range strings.Split(e.setting(ctx, "bot_names", ""), ",") {
		if item = strings.TrimSpace(item); item != "" {
			result = append(result, item)
		}
	}
	if account.Name != "" {
		result = append(result, account.Name)
	}
	if account.ID != "" {
		result = append(result, account.ID)
	}
	return result
}

// wakeNames are names a user may speak at the start of a message. Account.Username
// is intentionally absent: it is a wxid used for mention matching, not a name.
func (e *Engine) wakeNames(ctx context.Context, account channel.Account) []string {
	var result []string
	for _, item := range strings.Split(e.setting(ctx, "bot_names", ""), ",") {
		if item = strings.TrimSpace(item); item != "" {
			result = append(result, item)
		}
	}
	if account.Name != "" {
		result = append(result, account.Name)
	}
	return result
}

func (e *Engine) setting(ctx context.Context, key, fallback string) string {
	value, ok, err := e.store.GetSetting(ctx, key)
	if err != nil || !ok {
		return fallback
	}
	return value
}
