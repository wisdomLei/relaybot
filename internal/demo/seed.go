package demo

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/adapterpkg"
	"github.com/wisdomLei/relaybot/internal/config"
	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/internal/pluginpkg"
	"github.com/wisdomLei/relaybot/internal/security"
	"github.com/wisdomLei/relaybot/internal/store"
)

// SeedOptions describes one isolated demo data directory. Nothing in Seed
// touches an existing installation: it only writes under DataDir and refuses a
// data directory that already holds a non-demo database unless Overwrite is set.
type SeedOptions struct {
	DataDir       string
	ExePath       string
	AdminUser     string
	AdminPassword string
	Overwrite     bool
}

// SeedSummary is printed (and written to demo-seed.txt) after seeding so the
// start script can show a stable report even for a GUI-subsystem executable.
type SeedSummary struct {
	DataDir    string
	ListenHint string
	Adapters   []string
	Plugins    []string
	Messages   int
	Audits     int
	AccessRows int
}

type channelSpec struct {
	ID      string
	Name    string
	Account string
	Login   string
}

type adapterSpec struct {
	ID              string
	Version         string
	DisplayName     string
	ManifestVersion string // live manifest version for a deliberate install conflict
	Behavior        string
	Autostart       bool
	Channels        []channelSpec
}

type pluginSpec struct {
	ID          string
	Version     string
	DisplayName string
	Trigger     string
	Events      []string
	Tools       []protocol.ToolDescriptor
	Permissions []string
	AccessMode  string
	DataScope   string
	SendScope   string
	Behavior    string
	Autostart   bool
}

// Seed populates an isolated demo data directory: admin credentials, installed
// adapter/plugin packages that are really this executable in demo mode, access
// control rows, message history and audit records. It is safe to re-run.
func Seed(ctx context.Context, opts SeedOptions) (SeedSummary, error) {
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		return SeedSummary{}, errors.New("demo-seed: --data-dir is required")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return SeedSummary{}, err
	}
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return SeedSummary{}, err
	}
	dataDir = filepath.Clean(absolute)
	if guardedProductionDir(dataDir) {
		return SeedSummary{}, fmt.Errorf("demo-seed: refusing to write production data directory %q", dataDir)
	}

	exePath := strings.TrimSpace(opts.ExePath)
	if exePath == "" {
		exePath, err = os.Executable()
		if err != nil {
			return SeedSummary{}, fmt.Errorf("demo-seed: locate executable: %w", err)
		}
	}
	if info, statErr := os.Stat(exePath); statErr != nil || info.IsDir() {
		return SeedSummary{}, fmt.Errorf("demo-seed: executable %q is not readable", exePath)
	}

	// config.LoadWith reads RELAYBOT_DATA_DIR; set it here so the seed and the
	// host derive exactly the same package/database/log paths.
	if err := os.Setenv("RELAYBOT_DATA_DIR", dataDir); err != nil {
		return SeedSummary{}, err
	}
	cfg, err := config.LoadWith(config.LoadOptions{Root: filepath.Dir(exePath)})
	if err != nil {
		return SeedSummary{}, fmt.Errorf("demo-seed: load config: %w", err)
	}
	if !opts.Overwrite {
		if info, statErr := os.Stat(cfg.DBPath); statErr == nil && info.Size() > 0 {
			return SeedSummary{}, fmt.Errorf("demo-seed: %s already exists (pass --overwrite to reseed)", cfg.DBPath)
		}
	}

	database, err := store.Open(cfg.DBPath)
	if err != nil {
		return SeedSummary{}, fmt.Errorf("demo-seed: open store: %w", err)
	}
	defer database.Close()

	adminUser := strings.TrimSpace(opts.AdminUser)
	if adminUser == "" {
		adminUser = "admin"
	}
	if strings.TrimSpace(opts.AdminPassword) == "" {
		return SeedSummary{}, errors.New("demo-seed: --admin-password is required")
	}
	password := strings.TrimSpace(opts.AdminPassword)
	hash, err := security.HashPassword(password)
	if err != nil {
		return SeedSummary{}, err
	}
	if err := database.SetAdmin(ctx, adminUser, hash); err != nil {
		return SeedSummary{}, fmt.Errorf("demo-seed: save admin: %w", err)
	}

	work, err := os.MkdirTemp(dataDir, ".demo-seed-")
	if err != nil {
		return SeedSummary{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	summary := SeedSummary{DataDir: dataDir, ListenHint: "http://127.0.0.1:18990"}

	for _, spec := range demoAdapters() {
		pkg, err := installDemoAdapter(ctx, database, cfg, exePath, work, spec)
		if err != nil {
			return summary, fmt.Errorf("demo-seed: adapter %s: %w", spec.ID, err)
		}
		summary.Adapters = append(summary.Adapters,
			fmt.Sprintf("%s %s (%s)", pkg.ID, pkg.Version, stateWord(spec)))
	}
	for _, spec := range demoPlugins() {
		pkg, err := installDemoPlugin(ctx, database, cfg, exePath, work, spec)
		if err != nil {
			return summary, fmt.Errorf("demo-seed: plugin %s: %w", spec.ID, err)
		}
		summary.Plugins = append(summary.Plugins,
			fmt.Sprintf("%s %s (%s)", pkg.ID, pkg.Version, stateWord(spec)))
	}

	accessRows, err := seedAccess(ctx, database)
	if err != nil {
		return summary, fmt.Errorf("demo-seed: access: %w", err)
	}
	summary.AccessRows = accessRows

	messages, err := seedMessages(ctx, database)
	if err != nil {
		return summary, fmt.Errorf("demo-seed: messages: %w", err)
	}
	summary.Messages = messages

	audits, err := seedAudits(ctx, database)
	if err != nil {
		return summary, fmt.Errorf("demo-seed: audit: %w", err)
	}
	summary.Audits = audits

	credentials := fmt.Sprintf(
		"RelayBot 演示实例\nURL:      http://127.0.0.1:18990\n用户名:   %s\n密码:     %s\n数据目录: %s\n\n这份数据只属于演示实例，与 8090 生产数据无关。\n",
		adminUser, password, dataDir)
	if err := os.WriteFile(filepath.Join(dataDir, "demo-credentials.txt"), []byte(credentials), 0o600); err != nil {
		return summary, err
	}
	report := renderSummary(summary)
	_ = os.WriteFile(filepath.Join(dataDir, "demo-seed.txt"), []byte(report), 0o600)
	fmt.Print(report)
	return summary, nil
}

func stateWord(spec any) string {
	switch value := spec.(type) {
	case adapterSpec:
		switch {
		case value.Behavior == "sleep":
			return "启动中"
		case value.ManifestVersion != "" && value.ManifestVersion != value.Version:
			return "安装冲突"
		case value.Autostart:
			return "在线"
		default:
			return "离线"
		}
	case pluginSpec:
		switch {
		case value.Behavior == "sleep":
			return "启动中"
		case value.Autostart:
			return "在线"
		default:
			return "离线"
		}
	}
	return "未知"
}

func renderSummary(summary SeedSummary) string {
	var builder strings.Builder
	builder.WriteString("RelayBot 演示数据已就绪\n")
	builder.WriteString("数据目录: " + summary.DataDir + "\n")
	builder.WriteString("入口:     " + summary.ListenHint + "\n")
	builder.WriteString("适配器:\n")
	for _, row := range summary.Adapters {
		builder.WriteString("  - " + row + "\n")
	}
	builder.WriteString("插件:\n")
	for _, row := range summary.Plugins {
		builder.WriteString("  - " + row + "\n")
	}
	fmt.Fprintf(&builder, "消息 %d 条，审计 %d 条，访问控制 %d 条\n",
		summary.Messages, summary.Audits, summary.AccessRows)
	return builder.String()
}

// guardedProductionDir rejects the usual production locations. The demo is
// allowed to run from any other directory, but never in place of the real host.
func guardedProductionDir(path string) bool {
	clean := strings.ToLower(filepath.ToSlash(path))
	if strings.Contains(clean, "relaybot/data") && !strings.Contains(clean, "demo") {
		return true
	}
	if strings.HasSuffix(clean, "/relaybot/data") {
		return true
	}
	return false
}

func demoAdapters() []adapterSpec {
	return []adapterSpec{
		{
			ID: "wechat", Version: "1.4.2", DisplayName: "微信",
			Autostart: true,
			Channels: []channelSpec{
				{ID: "wechat", Name: "微信", Account: "RelayBot 助手", Login: "qr"},
				{ID: "wework", Name: "企业微信", Account: "RelayBot 值班号", Login: "qr"},
			},
		},
		{
			ID: "feishu", Version: "2.0.1", DisplayName: "飞书",
			Autostart: true,
			Channels: []channelSpec{
				{ID: "feishu", Name: "飞书", Account: "RelayBot 飞书机器人", Login: "qr"},
			},
		},
		{
			ID: "qq", Version: "0.9.8", DisplayName: "QQ",
			Behavior:  "sleep",
			Autostart: true,
			Channels: []channelSpec{
				{ID: "qq", Name: "QQ", Account: "RelayBot QQ 号", Login: "password"},
			},
		},
		{
			ID: "dingtalk", Version: "1.0.0", DisplayName: "钉钉",
			ManifestVersion: "1.2.0",
			Autostart:       true,
			Channels: []channelSpec{
				{ID: "dingtalk", Name: "钉钉", Account: "RelayBot 钉钉机器人", Login: "qr"},
			},
		},
		{
			ID: "wecom", Version: "1.1.0", DisplayName: "企业微信（备用）",
			Autostart: false,
			Channels: []channelSpec{
				{ID: "wecom-bak", Name: "企业微信备用", Account: "RelayBot 备用号", Login: "qr"},
			},
		},
	}
}

func demoPlugins() []pluginSpec {
	return []pluginSpec{
		{
			ID: "echo", Version: "2.1.0", DisplayName: "回声助手",
			Trigger:     "/echo",
			Events:      []string{"message.created"},
			Tools:       []protocol.ToolDescriptor{{Name: "echo", Description: "原样回显输入文本"}},
			Permissions: []string{"message.send", "history.query"},
			AccessMode:  "blacklist", DataScope: "scoped", SendScope: "scoped",
			Autostart: true,
		},
		{
			ID: "translate", Version: "1.3.0", DisplayName: "即时翻译",
			Trigger:     "/tr",
			Events:      []string{"message.created"},
			Tools:       []protocol.ToolDescriptor{{Name: "translate", Description: "翻译一段文本"}},
			Permissions: []string{"message.send", "history.query", "media.read"},
			// Requests all-history and all-send; the administrator has not decided
			// yet, so the panel shows the pending scope prompt.
			AccessMode: "blacklist", DataScope: "all", SendScope: "all",
			Autostart: true,
		},
		{
			ID: "digest", Version: "0.8.0", DisplayName: "每日摘要",
			Events:      []string{"message.created"},
			Permissions: []string{"history.query", "message.send"},
			AccessMode:  "whitelist", DataScope: "scoped", SendScope: "scoped",
			Autostart: false,
		},
		{
			ID: "guard", Version: "1.0.5", DisplayName: "群管护栏",
			Trigger:     "/guard",
			Events:      []string{"message.created", "message.recalled"},
			Tools:       []protocol.ToolDescriptor{{Name: "mute_member", Description: "禁言群成员"}},
			Permissions: []string{"message.recall", "message.send"},
			AccessMode:  "blacklist", DataScope: "scoped", SendScope: "all",
			Behavior:  "sleep",
			Autostart: true,
		},
	}
}

func adapterManifest(spec adapterSpec) protocol.Manifest {
	manifest := protocol.Manifest{
		Protocol:    protocol.Version,
		Kind:        protocol.KindAdapter,
		ID:          spec.ID,
		Version:     spec.Version,
		DisplayName: spec.DisplayName,
		Events:      []string{"message.created", "message.recalled", "account.status"},
		Capabilities: &protocol.Capabilities{
			Send: protocol.SendCapabilities{
				Text:  protocol.Capability{Support: "supported"},
				Image: protocol.Capability{Support: "supported"},
				File:  protocol.Capability{Support: "supported"},
				Voice: protocol.Capability{Support: "supported"},
			},
			Receive: protocol.ReceiveCapabilities{
				Text:  protocol.Capability{Support: "supported"},
				Image: protocol.Capability{Support: "supported"},
				File:  protocol.Capability{Support: "supported"},
				Voice: protocol.Capability{Support: "supported"},
				Quote: protocol.Capability{Support: "supported"},
			},
			Session: protocol.SessionCapabilities{
				RecallOwn: protocol.Capability{Support: "supported"},
			},
		},
	}
	for _, channelSpec := range spec.Channels {
		descriptor := protocol.ChannelDescriptor{
			ID:   channelSpec.ID,
			Name: channelSpec.Name,
			Account: protocol.Account{
				ID:     channelSpec.ID + "-account",
				Name:   channelSpec.Account,
				Online: true,
			},
		}
		if channelSpec.Login != "" {
			descriptor.Login = &protocol.LoginDescription{Methods: []string{channelSpec.Login}}
		}
		manifest.Channels = append(manifest.Channels, descriptor)
	}
	return manifest
}

func pluginManifest(spec pluginSpec) protocol.Manifest {
	manifest := protocol.Manifest{
		Protocol:    protocol.Version,
		Kind:        protocol.KindPlugin,
		ID:          spec.ID,
		Version:     spec.Version,
		DisplayName: spec.DisplayName,
		Trigger:     spec.Trigger,
		Events:      spec.Events,
		Tools:       spec.Tools,
		Permissions: spec.Permissions,
		Access: &protocol.AccessContribution{
			Mode:      spec.AccessMode,
			DataScope: spec.DataScope,
			SendScope: spec.SendScope,
		},
	}
	return manifest
}

func installDemoAdapter(ctx context.Context, database *store.Store, cfg config.Config, exePath, work string, spec adapterSpec) (adapterpkg.Package, error) {
	manifest := adapterManifest(spec)
	manifestRaw, err := json.Marshal(manifest)
	if err != nil {
		return adapterpkg.Package{}, err
	}
	args := []string{"--mode=demo-process"}
	if spec.Behavior != "" {
		args = append(args, "--demo-behavior="+spec.Behavior)
	}
	if spec.ManifestVersion != "" {
		args = append(args, "--demo-manifest-version="+spec.ManifestVersion)
	}
	document := map[string]any{
		"protocol":    adapterpkg.PackageProtocol,
		"type":        adapterpkg.PackageType,
		"id":          spec.ID,
		"version":     spec.Version,
		"displayName": spec.DisplayName,
		"entry":       exeName(),
		"args":        args,
		"autostart":   spec.Autostart,
		"platform":    map[string]string{"os": runtime.GOOS, "arch": runtime.GOARCH},
		"manifest":    json.RawMessage(manifestRaw),
	}
	zipPath := filepath.Join(work, spec.ID+".adapter.zip")
	if err := writeDemoZip(zipPath, "adapter.json", document, exePath); err != nil {
		return adapterpkg.Package{}, err
	}
	pkg, err := adapterpkg.Install(zipPath, cfg.AdapterPackagesDir)
	if err != nil {
		return adapterpkg.Package{}, err
	}
	return pkg, database.SaveAdapterInstallation(ctx, store.AdapterInstallation{
		AdapterID: pkg.ID, Version: pkg.Version, DisplayName: pkg.DisplayName,
		Entry: pkg.Entry, Args: pkg.Args, Env: pkg.Env, Autostart: spec.Autostart,
		Manifest: pkg.Manifest, PackageHash: pkg.PackageHash,
		ExecutableHash: pkg.ExecutableHash, PlatformOS: pkg.Platform.OS,
		PlatformArch: pkg.Platform.Arch, Private: pkg.Private,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
	})
}

func installDemoPlugin(ctx context.Context, database *store.Store, cfg config.Config, exePath, work string, spec pluginSpec) (pluginpkg.Package, error) {
	manifestRaw, err := json.Marshal(pluginManifest(spec))
	if err != nil {
		return pluginpkg.Package{}, err
	}
	args := []string{"--mode=demo-process"}
	if spec.Behavior != "" {
		args = append(args, "--demo-behavior="+spec.Behavior)
	}
	document := map[string]any{
		"id":          spec.ID,
		"version":     spec.Version,
		"displayName": spec.DisplayName,
		"entry":       exeName(),
		"args":        args,
		"autostart":   spec.Autostart,
		"runtime":     pluginpkg.RuntimeProcess,
		"manifest":    json.RawMessage(manifestRaw),
	}
	zipPath := filepath.Join(work, spec.ID+".plugin.zip")
	if err := writeDemoZip(zipPath, "plugin.json", document, exePath); err != nil {
		return pluginpkg.Package{}, err
	}
	pkg, err := pluginpkg.Install(zipPath, cfg.PluginPackagesDir)
	if err != nil {
		return pluginpkg.Package{}, err
	}
	if err := database.SavePluginInstallation(ctx, store.PluginInstallation{
		PluginID: pkg.ID, Version: pkg.Version, DisplayName: pkg.DisplayName,
		Entry: pkg.Entry, Args: pkg.Args, Env: pkg.Env, Autostart: spec.Autostart,
		Manifest: pkg.Manifest, PackageHash: pkg.PackageHash,
		ExecutableHash: pkg.ExecutableHash, Runtime: pkg.Runtime,
		Engine: pkg.Engine, Limits: pkg.Limits, RuntimePermissions: pkg.Permissions,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		return pkg, err
	}
	if err := seedPluginAccess(ctx, database, spec); err != nil {
		return pkg, err
	}
	return pkg, nil
}

// writeDemoZip writes one package zip whose entry is a copy of this executable.
// The entry is streamed so a 20 MiB binary is never held in memory twice.
func writeDemoZip(zipPath, documentName string, document any, exePath string) error {
	file, err := os.Create(zipPath)
	if err != nil {
		return err
	}
	writer := zip.NewWriter(file)
	documentRaw, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		file.Close()
		return err
	}
	entry, err := writer.Create(documentName)
	if err != nil {
		file.Close()
		return err
	}
	if _, err := entry.Write(documentRaw); err != nil {
		file.Close()
		return err
	}
	source, err := os.Open(exePath)
	if err != nil {
		file.Close()
		return err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		file.Close()
		return err
	}
	header := &zip.FileHeader{Name: exeName(), Method: zip.Deflate, Modified: info.ModTime()}
	header.SetMode(0o755)
	target, err := writer.CreateHeader(header)
	if err != nil {
		file.Close()
		return err
	}
	if _, err := io.Copy(target, source); err != nil {
		file.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func exeName() string {
	if runtime.GOOS == "windows" {
		return "relaybot.exe"
	}
	return "relaybot"
}

// seedPluginAccess stores the access-control picture the panel shows on a
// plugin card: delivery mode, conversation list and granted data/send scopes.
func seedPluginAccess(ctx context.Context, database *store.Store, spec pluginSpec) error {
	if err := database.EnsurePluginAccess(ctx, spec.ID, spec.AccessMode, spec.DataScope, spec.SendScope); err != nil {
		return err
	}
	if err := database.SetPluginAccessMode(ctx, spec.ID, spec.AccessMode); err != nil {
		return err
	}
	// translate keeps "all" as a pending request: no decision is recorded, which
	// is exactly what the authorization prompt in the panel renders.
	if spec.ID != "translate" {
		if err := database.SetPluginScope(ctx, spec.ID, "data_scope", spec.DataScope); err != nil {
			return err
		}
		if err := database.SetPluginScope(ctx, spec.ID, "send_scope", spec.SendScope); err != nil {
			return err
		}
	}
	switch spec.ID {
	case "echo":
		for _, conversation := range []string{"wechat/group-1001", "feishu/open-2002"} {
			if err := database.AddPluginAccessScope(ctx, spec.ID, conversation); err != nil {
				return err
			}
		}
	case "digest":
		for _, conversation := range []string{"wechat/group-1001", "dingtalk/cid-3003"} {
			if err := database.AddPluginAccessScope(ctx, spec.ID, conversation); err != nil {
				return err
			}
		}
	}
	if err := database.SyncPluginCapabilities(ctx, spec.ID, spec.Permissions); err != nil {
		return err
	}
	for index, capability := range spec.Permissions {
		// One decision stays pending so the permission section is not empty of
		// "待批准" either; the rest are granted.
		if spec.ID == "guard" && index == len(spec.Permissions)-1 {
			continue
		}
		if err := database.SetPluginCapability(ctx, spec.ID, capability, true); err != nil {
			return err
		}
	}
	return nil
}

type seededMessage struct {
	channel, conversation, conversationName, chatType, senderID, senderName string
	direction, body                                                         string
	minutesAgo                                                              int
	mentioned, recalled                                                     bool
	kind                                                                    string
}

func seedMessages(ctx context.Context, database *store.Store) (int, error) {
	rows := []seededMessage{
		{"wechat", "wechat/group-1001", "产品讨论组", domain.ChatGroup, "wechat/lisi", "李思", domain.DirectionInbound, "今晚的版本发布会推迟到 20:30，麻烦同步一下。", 220, false, false, ""},
		{"wechat", "wechat/group-1001", "产品讨论组", domain.ChatGroup, "wechat/bot", "RelayBot 助手", domain.DirectionOutbound, "收到，已同步到钉钉值班群。", 218, false, false, ""},
		{"wechat", "wechat/group-1001", "产品讨论组", domain.ChatGroup, "wechat/wangwu", "王武", domain.DirectionInbound, "@RelayBot 助手 帮我查一下昨天的构建结果", 210, true, false, ""},
		{"wechat", "wechat/group-1001", "产品讨论组", domain.ChatGroup, "wechat/wangwu", "王武", domain.DirectionInbound, "这条是误发的消息", 180, false, true, ""},
		{"wechat", "wechat/private-zhaoliu", "赵六", domain.ChatPrivate, "wechat/zhaoliu", "赵六", domain.DirectionInbound, "演示环境的截图我放在共享盘了。", 150, false, false, ""},
		{"feishu", "feishu/open-2002", "张工", domain.ChatPrivate, "feishu/zhang", "张工", domain.DirectionInbound, "翻译插件今天下午能上线吗？", 130, false, false, ""},
		{"feishu", "feishu/open-2002", "张工", domain.ChatPrivate, "feishu/bot", "RelayBot 飞书机器人", domain.DirectionOutbound, "已经在演示实例里跑通，等待审批数据范围。", 128, false, false, ""},
		{"feishu", "feishu/open-2002", "张工", domain.ChatPrivate, "feishu/zhang", "张工", domain.DirectionInbound, "好的，审批我下午处理。", 96, false, false, ""},
		{"dingtalk", "dingtalk/cid-3003", "运维值班", domain.ChatGroup, "dingtalk/ops", "值班机器人", domain.DirectionInbound, "20:05 生产环境健康检查通过。", 70, false, false, ""},
		{"dingtalk", "dingtalk/cid-3003", "运维值班", domain.ChatGroup, "dingtalk/bot", "RelayBot 钉钉机器人", domain.DirectionOutbound, "已记录。异常告警会转发到微信。", 68, false, false, ""},
		{"qq", "qq/group-4004", "测试群", domain.ChatGroup, "qq/tester", "测试同学", domain.DirectionInbound, "QQ 适配器还在启动中，先别发消息。", 35, false, false, ""},
	}
	now := time.Now()
	added := 0
	for index, row := range rows {
		message := domain.Message{
			ChannelID:        row.channel,
			ExternalID:       fmt.Sprintf("demo-%s-%03d", row.channel, index+1),
			EventID:          fmt.Sprintf("demo-event-%03d", index+1),
			ConversationID:   row.conversation,
			ConversationName: row.conversationName,
			ChatType:         row.chatType,
			SenderID:         row.senderID,
			SenderName:       row.senderName,
			Direction:        row.direction,
			Kind:             nonEmpty(row.kind, "chat"),
			MessageType:      "text",
			Body:             row.body,
			AIText:           row.body,
			Mentioned:        row.mentioned,
			Recalled:         row.recalled,
			Timestamp:        now.Add(-time.Duration(row.minutesAgo) * time.Minute),
			CreatedAt:        now.Add(-time.Duration(row.minutesAgo) * time.Minute),
		}
		if row.recalled {
			message.RecalledAt = message.Timestamp.Add(time.Minute)
			message.RecalledBy = row.senderID
		}
		if _, _, err := database.SaveMessage(ctx, message); err != nil {
			return added, err
		}
		added++
	}
	return added, nil
}

func seedAudits(ctx context.Context, database *store.Store) (int, error) {
	rows := [][4]string{
		{"admin", "adapter.install", "wechat", "安装 1.4.2"},
		{"admin", "adapter.start", "wechat", "面板启动"},
		{"admin", "adapter.autostart", "feishu", "开启"},
		{"admin", "plugin.install", "translate", "安装 1.3.0"},
		{"admin", "plugin.capability.grant", "echo", "history.query"},
		{"admin", "plugin.access.mode", "digest", "whitelist"},
		{"admin", "conversation.mode.set", "wechat/group-1001", "ambient"},
		{"admin", "plugin.scope.send", "guard", "all"},
	}
	for _, row := range rows {
		if err := database.AddAudit(ctx, row[0], row[1], row[2], row[3]); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

func seedAccess(ctx context.Context, database *store.Store) (int, error) {
	settings := map[string]string{
		"channel.wechat.mode":                 "addressed",
		"channel.wechat.owner":                "wechat/wangwu",
		"channel.wework.mode":                 "addressed",
		"channel.wework.owner":                "wechat/wangwu",
		"channel.feishu.mode":                 "owner",
		"channel.feishu.owner":                "feishu/zhang",
		"channel.dingtalk.mode":               "addressed",
		"channel.dingtalk.owner":              "dingtalk/ops",
		"conversation.wechat/group-1001.mode": "ambient",
		"conversation.feishu/open-2002.mode":  "owner",
		"conversation.dingtalk/cid-3003.mode": "addressed",
	}
	for key, value := range settings {
		if err := database.SetSetting(ctx, key, value); err != nil {
			return 0, err
		}
	}
	return len(settings), nil
}

func nonEmpty(value, fallback string) string {
	if strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}
