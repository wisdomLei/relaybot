package ctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/wisdomLei/relaybot/internal/config"
)

// Exit codes are part of the documented CLI contract:
//
//	0  success
//	1  local usage or configuration error (nothing was sent)
//	2  host not reachable (no runtime.json, connection refused, timeout)
//	3  authentication problem (missing token file, 401/403)
//	4  the host answered but refused the request (404/405/409/5xx)
const (
	exitOK              = 0
	exitUsage           = 1
	exitHostUnavailable = 2
	exitAuth            = 3
	exitRequest         = 4
)

// apiVersion is the control API version this CLI speaks.
const apiVersion = "1"

const usageText = `用法：
  relaybot ctl [--config <path>] [--data-dir <path>] [--json] plugin <命令>

命令：
  plugin list                    列出已安装插件及进程状态
  plugin status <id>             查看一个插件的状态
  plugin start <id>              启动插件（已在运行时不重复启动）
  plugin stop <id>               停止插件（已停止时不重复停止）
  plugin restart <id>            重启插件（未运行时等价于 start）
  plugin logs <id> [--tail N]    输出插件最近 N 行日志（默认 200，范围 1..2000）

全局参数可出现在子命令前后：
  --config <path>   指定 relaybot.json
  --data-dir <path> 覆盖数据目录（优先于 --config 与 RELAYBOT_DATA_DIR）
  --json            成功时输出宿主返回的 JSON，失败时输出错误信封

退出码：0 成功；1 用法错误；2 宿主未运行或不可达；3 鉴权失败；4 请求被拒绝。
`

// processStdout/processStderr are the handles the process started with. On
// Windows, attachConsole may replace os.Stdout/os.Stderr with the parent
// console; callers pass the original os.Stdout into Run, so Run re-reads the
// package variables when it sees those original writers.
var (
	processStdout io.Writer = os.Stdout
	processStderr io.Writer = os.Stderr
)

// Run is the `relaybot ctl` entry point. It returns the process exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	// A GUI-subsystem Windows build has no console of its own. Attaching to the
	// parent console restores interactive output; redirection and pipes already
	// work without it.
	attachConsole()
	if stdout == nil || stdout == processStdout {
		stdout = os.Stdout
	}
	if stderr == nil || stderr == processStderr {
		stderr = os.Stderr
	}

	options, rest, err := splitGlobalArgs(args)
	if err != nil {
		usage(stderr)
		fmt.Fprintf(stderr, "relaybot ctl: %v\n", err)
		return exitUsage
	}
	command, pluginID, tail, err := parseCommand(rest)
	if err != nil {
		usage(stderr)
		fmt.Fprintf(stderr, "relaybot ctl: %v\n", err)
		return exitUsage
	}

	cfg, err := config.LoadWith(config.LoadOptions{ConfigPath: options.configPath})
	if err != nil {
		fmt.Fprintf(stderr, "relaybot ctl: %v\n", err)
		return exitUsage
	}
	dataDir := cfg.DataDir
	if override := strings.TrimSpace(options.dataDir); override != "" {
		dataDir = override
	}
	listen, token, code := loadHost(stderr, dataDir)
	if code != exitOK {
		return code
	}

	client := newClient(listen, token)
	ctx := context.Background()
	ping, err := client.Ping(ctx)
	if err != nil {
		return reportError(stderr, err, options.asJSON)
	}
	if ping.Version != apiVersion {
		message := fmt.Sprintf("宿主控制接口版本 %q 与 CLI 预期的 %q 不一致", ping.Version, apiVersion)
		if options.asJSON {
			writeErrorEnvelope(stderr, "internal", message)
		} else {
			fmt.Fprintf(stderr, "relaybot ctl: %s\n", message)
		}
		return exitRequest
	}

	result, err := execute(ctx, client, command, pluginID, tail)
	if err != nil {
		return reportError(stderr, err, options.asJSON)
	}
	return writeResult(stdout, stderr, options.asJSON, command, result)
}

type runOptions struct {
	configPath string
	dataDir    string
	asJSON     bool
}

// splitGlobalArgs removes the global flags from anywhere in the argument list
// and keeps the remaining positional tokens in order.
func splitGlobalArgs(args []string) (runOptions, []string, error) {
	var options runOptions
	rest := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch {
		case arg == "--json":
			options.asJSON = true
		case arg == "--config" || arg == "--data-dir":
			if index+1 >= len(args) {
				return options, nil, fmt.Errorf("%s 需要一个参数值", arg)
			}
			index++
			if arg == "--config" {
				options.configPath = args[index]
			} else {
				options.dataDir = args[index]
			}
		case strings.HasPrefix(arg, "--config="):
			options.configPath = strings.TrimPrefix(arg, "--config=")
		case strings.HasPrefix(arg, "--data-dir="):
			options.dataDir = strings.TrimPrefix(arg, "--data-dir=")
		default:
			rest = append(rest, arg)
		}
	}
	return options, rest, nil
}

// parseCommand validates the positional command and its own flags.
func parseCommand(rest []string) (command, pluginID string, tail int, err error) {
	if len(rest) == 0 || rest[0] != "plugin" {
		return "", "", 0, errors.New("缺少子命令（可用：plugin）")
	}
	if len(rest) < 2 {
		return "", "", 0, errors.New("缺少 plugin 子命令")
	}
	switch rest[1] {
	case "list":
		if len(rest) != 2 {
			return "", "", 0, fmt.Errorf("list 不接受参数 %q", rest[2:])
		}
		return "list", "", 0, nil
	case "status", "start", "stop", "restart":
		if len(rest) < 3 {
			return "", "", 0, fmt.Errorf("%s 需要插件 ID", rest[1])
		}
		if len(rest) != 3 {
			return "", "", 0, fmt.Errorf("%s 只接受一个插件 ID，多余参数 %q", rest[1], rest[3:])
		}
		return rest[1], rest[2], 0, nil
	case "logs":
		if len(rest) < 3 {
			return "", "", 0, errors.New("logs 需要插件 ID")
		}
		pluginID = rest[2]
		tail = 200
		extra := rest[3:]
		for index := 0; index < len(extra); index++ {
			arg := extra[index]
			switch {
			case arg == "--tail":
				if index+1 >= len(extra) {
					return "", "", 0, errors.New("--tail 需要一个整数")
				}
				index++
				value, convErr := strconv.Atoi(extra[index])
				if convErr != nil {
					return "", "", 0, fmt.Errorf("--tail 必须是整数，收到 %q", extra[index])
				}
				tail = clampTail(value)
			case strings.HasPrefix(arg, "--tail="):
				value, convErr := strconv.Atoi(strings.TrimPrefix(arg, "--tail="))
				if convErr != nil {
					return "", "", 0, fmt.Errorf("--tail 必须是整数，收到 %q", arg)
				}
				tail = clampTail(value)
			default:
				return "", "", 0, fmt.Errorf("未知参数 %q", arg)
			}
		}
		return "logs", pluginID, tail, nil
	default:
		return "", "", 0, fmt.Errorf("未知 plugin 子命令 %q", rest[1])
	}
}

func clampTail(value int) int {
	if value < 1 {
		return 1
	}
	if value > 2000 {
		return 2000
	}
	return value
}

type hostRuntime struct {
	PID           int    `json:"pid"`
	Listen        string `json:"listen"`
	SetupRequired bool   `json:"setup_required"`
}

// loadHost reads runtime.json and the control token from dataDir. The error
// messages never include the token value.
func loadHost(stderr io.Writer, dataDir string) (listen, token string, code int) {
	runtimePath := filepath.Join(dataDir, "runtime.json")
	raw, err := os.ReadFile(runtimePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "host 未运行：没有 runtime.json（%s）\n", runtimePath)
			return "", "", exitHostUnavailable
		}
		fmt.Fprintf(stderr, "读取 runtime.json 失败：%v（%s）\n", err, runtimePath)
		return "", "", exitHostUnavailable
	}
	var info hostRuntime
	if err := json.Unmarshal(raw, &info); err != nil {
		fmt.Fprintf(stderr, "解析 runtime.json 失败：%v（%s）\n", err, runtimePath)
		return "", "", exitHostUnavailable
	}
	listen = strings.TrimSpace(info.Listen)
	if listen == "" {
		fmt.Fprintf(stderr, "runtime.json 没有 listen 地址（%s）\n", runtimePath)
		return "", "", exitHostUnavailable
	}

	tokenPath := filepath.Join(dataDir, "secrets", "ctl.token")
	tokenRaw, err := os.ReadFile(tokenPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "令牌文件缺失，删除后重启宿主会重新生成（%s）\n", tokenPath)
		} else {
			fmt.Fprintf(stderr, "读取令牌文件失败：%v（%s）\n", err, tokenPath)
		}
		return "", "", exitAuth
	}
	token = strings.TrimSpace(string(tokenRaw))
	if token == "" {
		fmt.Fprintf(stderr, "令牌文件缺失，删除后重启宿主会重新生成（%s）\n", tokenPath)
		return "", "", exitAuth
	}
	return listen, token, exitOK
}

// execute runs the requested command and returns its JSON payload.
func execute(ctx context.Context, client *client, command, pluginID string, tail int) (any, error) {
	switch command {
	case "list":
		return client.List(ctx)
	case "status":
		return client.Status(ctx, pluginID)
	case "start":
		return client.Start(ctx, pluginID)
	case "stop":
		return client.Stop(ctx, pluginID)
	case "restart":
		return client.Restart(ctx, pluginID)
	case "logs":
		return client.Logs(ctx, pluginID, tail)
	default:
		return nil, fmt.Errorf("未知子命令 %q", command)
	}
}

// writeResult prints the successful response: raw JSON with --json, otherwise a
// short human-readable summary (or the log text for logs).
func writeResult(stdout, stderr io.Writer, asJSON bool, command string, result any) int {
	if asJSON {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(result); err != nil {
			fmt.Fprintf(stderr, "写入输出失败：%v\n", err)
			return exitUsage
		}
		return exitOK
	}
	switch command {
	case "list":
		list, _ := result.(pluginList)
		writer := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		for _, plugin := range list.Plugins {
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\n",
				plugin.PluginID, plugin.Version, pluginState(plugin), plugin.Entry)
		}
		_ = writer.Flush()
	case "status", "start", "stop", "restart":
		plugin, _ := result.(pluginStatus)
		writer := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\n",
			plugin.PluginID, plugin.Version, pluginState(plugin), plugin.Entry)
		_ = writer.Flush()
	case "logs":
		logs, _ := result.(logsResult)
		_, _ = io.WriteString(stdout, logs.Log)
	}
	return exitOK
}

func pluginState(plugin pluginStatus) string {
	state := "stopped"
	if plugin.Running {
		state = fmt.Sprintf("running pid=%d", plugin.PID)
	}
	if plugin.StatusError != "" {
		state += " (" + plugin.StatusError + ")"
	}
	return state
}

// reportError maps a failed request to its exit code and writes either the
// human-readable message or the documented JSON error envelope.
func reportError(stderr io.Writer, err error, asJSON bool) int {
	code := exitHostUnavailable
	envelopeCode := "unreachable"
	message := err.Error()
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			code = exitAuth
		default:
			code = exitRequest
		}
		envelopeCode = apiErr.Code
		if envelopeCode == "" {
			envelopeCode = "internal"
		}
		message = apiErr.Message
	}
	if asJSON {
		writeErrorEnvelope(stderr, envelopeCode, message)
	} else {
		fmt.Fprintf(stderr, "relaybot ctl: %s\n", message)
	}
	return code
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeErrorEnvelope(stderr io.Writer, code, message string) {
	encoder := json.NewEncoder(stderr)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(errorEnvelope{Error: errorBody{Code: code, Message: message}})
}

func usage(w io.Writer) {
	_, _ = io.WriteString(w, usageText)
}
