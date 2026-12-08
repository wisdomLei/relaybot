package pluginruntime

import (
	"context"
	"fmt"
	"strings"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/dispatch"
)

// HandleBotCommand runs one owner /bot command. The engine has already checked
// that the sender is the channel owner and that /bot is the leading token.
func (r *Runtime) HandleBotCommand(ctx context.Context, command dispatch.BotCommand) {
	reply := r.executeBotCommand(ctx, command)
	if strings.TrimSpace(reply) == "" {
		return
	}
	if err := r.sendText(ctx, command, reply); err != nil {
		r.logger.Warn("bot command reply failed", "channel", command.ChannelID,
			"conversation", command.ConversationID, "error", err)
	}
}

func (r *Runtime) executeBotCommand(ctx context.Context, command dispatch.BotCommand) string {
	fields := strings.Fields(strings.TrimSpace(command.Command))
	if len(fields) == 0 || fields[0] == "help" {
		return botHelp()
	}
	switch fields[0] {
	case "status":
		return r.botStatus()
	case "plugins":
		return r.botPlugins()
	default:
		return "未知命令。\n" + botHelp()
	}
}

func botHelp() string {
	return strings.Join([]string{
		"宿主命令：",
		"/bot help — 显示本帮助",
		"/bot status — 宿主、渠道、插件状态",
		"/bot plugins — 在线插件与触发器",
		"插件的宿主服务授权在管理面板的插件页里决定。",
	}, "\n")
}

func (r *Runtime) botStatus() string {
	plugins := r.Plugins()
	channels := r.hub.IDs()
	triggers := r.table.Triggers()
	online := 0
	for _, id := range channels {
		if r.status == nil {
			online++
			continue
		}
		status, ok := r.status.Get(id)
		if !ok || status.State == "" || status.State == channel.AccountOnline {
			online++
		}
	}
	return fmt.Sprintf("宿主在线。\n渠道：%d 个（%d 个可用）\n插件：%d 个\n触发器：%d 个",
		len(channels), online, len(plugins), len(triggers))
}

func (r *Runtime) botPlugins() string {
	plugins := r.Plugins()
	if len(plugins) == 0 {
		return "当前没有在线插件。"
	}
	lines := []string{"在线插件："}
	for _, id := range plugins {
		manifest, _ := r.Manifest(id)
		parts := []string{id}
		if manifest.Trigger != "" {
			parts = append(parts, "trigger="+manifest.Trigger)
		}
		events := make([]string, 0, len(manifest.Events))
		events = append(events, manifest.Events...)
		if len(events) > 0 {
			parts = append(parts, "events="+strings.Join(events, ","))
		}
		if len(manifest.Tools) > 0 {
			names := make([]string, 0, len(manifest.Tools))
			for _, tool := range manifest.Tools {
				names = append(names, tool.Name)
			}
			parts = append(parts, "tools="+strings.Join(names, ","))
		}
		lines = append(lines, "  "+strings.Join(parts, "  "))
	}
	triggers := r.table.Triggers()
	if len(triggers) > 0 {
		lines = append(lines, "", "触发器：")
		for trigger, pluginID := range triggers {
			lines = append(lines, "  "+trigger+" → "+pluginID)
		}
	}
	return strings.Join(lines, "\n")
}

func (r *Runtime) sendText(ctx context.Context, command dispatch.BotCommand, text string) error {
	target := channel.Conversation{
		ChannelID: command.ChannelID,
		ID:        command.ConversationID,
		ChatType:  command.ChatType,
	}
	outbound := channel.Outbound{
		Target:   target,
		Segments: []channel.Segment{{Type: channel.SegmentText, Text: text}},
	}
	unscopeOutbound(command.ChannelID, &outbound)
	receipt, err := r.hub.Send(ctx, command.ChannelID, outbound)
	if err != nil {
		return err
	}
	r.persistReceipt(ctx, target, outbound, receipt)
	return nil
}
