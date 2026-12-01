// Command echo is the bundled example plugin. It declares one keyword
// capability and one slash command.
package main

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/golemwx/sdk/capability"
	"github.com/golemwx/sdk/command"
	"github.com/golemwx/sdk/plugin"

	"relaybot/internal/domain"
)

type Echo struct{ *plugin.Base }

func New() *Echo { return &Echo{Base: plugin.NewBase()} }

func (*Echo) Metadata() plugin.Metadata {
	return plugin.Metadata{
		ID: "echo", Name: "回显插件", Description: "示例关键字与命令插件",
		Author: "relaybot", Version: "1.0.0",
	}
}

func (*Echo) Capabilities() []capability.Spec {
	return []capability.Spec{{
		Name: domain.CapabilityKeyword, Description: "回显关键字参数",
		InputType: "application/json", OutputType: "application/json",
	}}
}

func (*Echo) OnCapability(_ context.Context, request capability.Request) (capability.Result, error) {
	if request.Name != domain.CapabilityKeyword {
		return capability.Result{}, nil
	}
	var keyword domain.KeywordRequest
	if err := json.Unmarshal(request.Payload, &keyword); err != nil {
		return capability.Result{}, err
	}
	text := strings.TrimSpace(keyword.Arguments)
	if text == "" {
		text = "你好，我是回显插件。用法：echo 你好"
	} else {
		text = "回显：" + text
	}
	payload, err := json.Marshal(domain.Decision{Action: "reply", Text: text})
	if err != nil {
		return capability.Result{}, err
	}
	return capability.Result{ContentType: "application/json", Payload: payload}, nil
}

func (*Echo) Commands() any { return &Commands{} }

type Commands struct {
	Echo EchoCommand `cmd:"" name:"echo" help:"回显文本"`
}

type EchoCommand struct {
	Text []string `arg:"" name:"text" help:"要回显的文本"`
}

func (c EchoCommand) Run(ctx context.Context, _ *Echo, reply command.Reply) error {
	text := strings.Join(c.Text, " ")
	if text == "" {
		text = "你好，我是回显插件。"
	}
	return reply.Text(ctx, "回显："+text)
}

func main() { plugin.Serve(New()) }
