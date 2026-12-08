package scriptplugin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dop251/goja"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// contextObject builds the per-invocation `ctx` value. All host access goes
// through the plugin session: the script has no filesystem, process or raw
// socket handle.
func (p *jsProgram) contextObject(vm *goja.Runtime, callCtx context.Context,
	invocation *protocol.Invocation) (*goja.Object, error) {
	obj := vm.NewObject()
	if invocation != nil {
		raw, err := json.Marshal(invocation)
		if err != nil {
			return nil, err
		}
		value, err := jsonValue(vm, raw)
		if err != nil {
			return nil, err
		}
		_ = obj.Set("invocation", value)
		invocationObject := value.ToObject(vm)
		_ = obj.Set("kind", string(invocation.Kind))
		_ = obj.Set("channelId", invocation.ChannelID)
		_ = obj.Set("conversation", invocationObject.Get("conversation"))
		_ = obj.Set("message", invocationObject.Get("message"))
		_ = obj.Set("messageId", invocation.MessageID)
		_ = obj.Set("sender", invocationObject.Get("sender"))
		_ = obj.Set("body", invocation.Body)
		_ = obj.Set("segments", invocationObject.Get("segments"))
		_ = obj.Set("mentions", invocationObject.Get("mentions"))
		_ = obj.Set("quote", invocationObject.Get("quote"))
		_ = obj.Set("trigger", invocation.Trigger)
		_ = obj.Set("args", invocation.Args)
		_ = obj.Set("receivedAt", invocation.ReceivedAt)
	}
	config, err := jsonValue(vm, p.currentConfig())
	if err != nil {
		return nil, err
	}
	_ = obj.Set("config", config)

	api := &contextAPI{program: p, vm: vm, ctx: callCtx, invocation: invocation}
	api.expose(obj, "reply", api.reply)
	api.expose(obj, "send", api.send)
	api.expose(obj, "recall", api.recall)
	api.expose(obj, "log", api.log)

	history := vm.NewObject()
	api.expose(history, "query", api.historyQuery)
	api.expose(history, "get", api.historyGet)
	_ = obj.Set("history", history)

	media := vm.NewObject()
	api.expose(media, "read", api.mediaRead)
	api.expose(media, "download", api.mediaDownload)
	api.expose(media, "put", api.mediaPut)
	_ = obj.Set("media", media)

	tools := vm.NewObject()
	api.expose(tools, "list", api.toolsList)
	api.expose(tools, "call", api.toolsCall)
	_ = obj.Set("tools", tools)

	channels := vm.NewObject()
	api.expose(channels, "list", api.channelsList)
	_ = obj.Set("channels", channels)

	capabilities := vm.NewObject()
	api.expose(capabilities, "get", api.capabilitiesGet)
	_ = obj.Set("capabilities", capabilities)

	storage := vm.NewObject()
	api.expose(storage, "get", api.storageGet)
	api.expose(storage, "set", api.storageSet)
	api.expose(storage, "delete", api.storageDelete)
	api.expose(storage, "list", api.storageList)
	_ = obj.Set("storage", storage)

	httpAPI := vm.NewObject()
	api.expose(httpAPI, "fetch", api.httpFetch)
	_ = obj.Set("http", httpAPI)
	return obj, nil
}

// expose binds one ctx method. A host-side failure is thrown as a JS error
// carrying err.code; returning the bare Go error would only expose a message.
func (a *contextAPI) expose(target *goja.Object, name string,
	fn func(...goja.Value) (goja.Value, error)) {
	_ = target.Set(name, func(call goja.FunctionCall) goja.Value {
		value, err := fn(call.Arguments...)
		if err != nil {
			panic(newScriptError(a.vm, err))
		}
		return value
	})
}

type contextAPI struct {
	program    *jsProgram
	vm         *goja.Runtime
	ctx        context.Context
	invocation *protocol.Invocation
}

func (a *contextAPI) reply(args ...goja.Value) (goja.Value, error) {
	if len(args) == 0 || goja.IsUndefined(args[0]) || goja.IsNull(args[0]) {
		return nil, invalidArgs("ctx.reply: text or segments are required")
	}
	segments, err := a.segments(args[0])
	if err != nil {
		return nil, err
	}
	target, err := a.defaultTarget()
	if err != nil {
		return nil, err
	}
	return a.sendMessage(target, segments)
}

func (a *contextAPI) send(args ...goja.Value) (goja.Value, error) {
	if len(args) < 2 {
		return nil, invalidArgs("ctx.send: target and segments are required")
	}
	target, err := a.conversation(args[0])
	if err != nil {
		return nil, err
	}
	segments, err := a.segments(args[1])
	if err != nil {
		return nil, err
	}
	return a.sendMessage(target, segments)
}

func (a *contextAPI) recall(args ...goja.Value) (goja.Value, error) {
	if len(args) == 0 || goja.IsUndefined(args[0]) || goja.IsNull(args[0]) {
		return nil, invalidArgs("ctx.recall: message reference is required")
	}
	payload := map[string]any{}
	exported, err := exportAny(args[0])
	if err != nil {
		return nil, err
	}
	switch typed := exported.(type) {
	case float64:
		payload["messageId"] = int64(typed)
	case map[string]any:
		for _, key := range []string{"messageId", "message_id", "id"} {
			if value, ok := typed[key]; ok {
				if number, ok := jsonNumber(value); ok {
					payload["messageId"] = number
					break
				}
			}
		}
		if reason, ok := typed["reason"].(string); ok {
			payload["reason"] = reason
		}
		if channelID, ok := typed["channelId"].(string); ok {
			payload["channelId"] = channelID
		}
	default:
		return nil, invalidArgs("ctx.recall: message reference must be an object or message id")
	}
	if _, ok := payload["messageId"]; !ok {
		return nil, invalidArgs("ctx.recall: messageId is required")
	}
	if _, ok := payload["channelId"]; !ok && a.invocation != nil {
		payload["channelId"] = a.invocation.ChannelID
	}
	if _, ok := payload["channelId"]; !ok {
		return nil, invalidArgs("ctx.recall: channelId is required outside an invocation")
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return a.call("message.recall", encoded)
}

func (a *contextAPI) historyQuery(args ...goja.Value) (goja.Value, error) {
	payload, err := a.payload(args)
	if err != nil {
		return nil, err
	}
	return a.call("history.query", payload)
}

func (a *contextAPI) historyGet(args ...goja.Value) (goja.Value, error) {
	payload, err := a.payload(args)
	if err != nil {
		return nil, err
	}
	return a.call("history.get", payload)
}

func (a *contextAPI) mediaRead(args ...goja.Value) (goja.Value, error) {
	payload, err := a.payload(args)
	if err != nil {
		return nil, err
	}
	return a.call("media.read", payload)
}

func (a *contextAPI) mediaDownload(args ...goja.Value) (goja.Value, error) {
	if len(args) == 0 || goja.IsUndefined(args[0]) || goja.IsNull(args[0]) {
		return nil, invalidArgs("ctx.media.download: blobId is required")
	}
	blobID := strings.TrimSpace(args[0].String())
	if blobID == "" {
		return nil, invalidArgs("ctx.media.download: blobId is required")
	}
	if a.program.options.Host == nil {
		return nil, errors.New("ctx.media.download: host is not available")
	}
	data, mime, err := a.program.options.Host.DownloadBlob(a.ctx, blobID)
	if err != nil {
		return nil, err
	}
	if len(data) > a.program.maxResponse {
		return nil, withCode(ScriptQuotaExceeded,
			fmt.Errorf("ctx.media.download: blob exceeds %d bytes", a.program.maxResponse))
	}
	result := map[string]any{
		"blobId": blobID,
		"mime":   mime,
		"size":   len(data),
		"data":   base64.StdEncoding.EncodeToString(data),
	}
	return jsFromAny(a.vm, result), nil
}

func (a *contextAPI) mediaPut(args ...goja.Value) (goja.Value, error) {
	if len(args) < 1 || goja.IsUndefined(args[0]) || goja.IsNull(args[0]) {
		return nil, invalidArgs("ctx.media.put: base64 data is required")
	}
	encoded := strings.TrimSpace(args[0].String())
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(encoded)
	}
	if err != nil {
		return nil, invalidArgs("ctx.media.put: base64 data is invalid")
	}
	if len(data) > a.program.maxResponse {
		return nil, withCode(ScriptQuotaExceeded,
			fmt.Errorf("ctx.media.put: data exceeds %d bytes", a.program.maxResponse))
	}
	meta := map[string]any{}
	if len(args) > 1 && !goja.IsUndefined(args[1]) && !goja.IsNull(args[1]) {
		exported, err := exportAny(args[1])
		if err != nil {
			return nil, err
		}
		if object, ok := exported.(map[string]any); ok {
			meta = object
		}
	}
	mime := "application/octet-stream"
	if value, ok := meta["mime"].(string); ok && strings.TrimSpace(value) != "" {
		mime = value
	}
	if a.program.options.Host == nil {
		return nil, errors.New("ctx.media.put: host is not available")
	}
	blobID, err := a.program.options.Host.UploadBlob(a.ctx, mime, data)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(map[string]string{"blobId": blobID})
	if err != nil {
		return nil, err
	}
	return a.call("media.put", payload)
}

func (a *contextAPI) toolsList(args ...goja.Value) (goja.Value, error) {
	return a.call("tools.list", json.RawMessage(`{}`))
}

func (a *contextAPI) toolsCall(args ...goja.Value) (goja.Value, error) {
	if len(args) == 0 || goja.IsUndefined(args[0]) || goja.IsNull(args[0]) {
		return nil, invalidArgs("ctx.tools.call: name is required")
	}
	name := strings.TrimSpace(args[0].String())
	if name == "" {
		return nil, invalidArgs("ctx.tools.call: name is required")
	}
	arguments := json.RawMessage(`{}`)
	if len(args) > 1 && !goja.IsUndefined(args[1]) && !goja.IsNull(args[1]) {
		raw, present, err := exportJSON(args[1])
		if err != nil {
			return nil, err
		}
		if present && len(raw) > 0 {
			arguments = raw
		}
	}
	payload, err := json.Marshal(map[string]any{"name": name, "arguments": arguments})
	if err != nil {
		return nil, err
	}
	return a.call("tools.call", payload)
}

func (a *contextAPI) channelsList(args ...goja.Value) (goja.Value, error) {
	return a.call("channels.list", json.RawMessage(`{}`))
}

func (a *contextAPI) capabilitiesGet(args ...goja.Value) (goja.Value, error) {
	payload, err := a.payload(args)
	if err != nil {
		return nil, err
	}
	return a.call("capabilities.get", payload)
}

func (a *contextAPI) log(args ...goja.Value) (goja.Value, error) {
	level := "info"
	message := ""
	if len(args) > 0 {
		level = strings.ToLower(strings.TrimSpace(args[0].String()))
	}
	if len(args) > 1 {
		message = args[1].String()
	} else if len(args) == 1 {
		message = args[0].String()
		level = "info"
	}
	if a.program.options.Host != nil {
		a.program.options.Host.Log(level, message)
	} else {
		a.program.logger.Info(message, "level", level)
	}
	return goja.Undefined(), nil
}

func (a *contextAPI) storageGet(args ...goja.Value) (goja.Value, error) {
	if err := a.storageAllowed(); err != nil {
		return nil, err
	}
	key, err := a.key(args)
	if err != nil {
		return nil, err
	}
	value, found, err := a.program.storage.get(key)
	if err != nil {
		return nil, err
	}
	if !found {
		return goja.Null(), nil
	}
	return jsonValue(a.vm, value)
}

func (a *contextAPI) storageSet(args ...goja.Value) (goja.Value, error) {
	if err := a.storageAllowed(); err != nil {
		return nil, err
	}
	if len(args) < 2 {
		return nil, invalidArgs("ctx.storage.set: key and value are required")
	}
	key, err := a.key(args)
	if err != nil {
		return nil, err
	}
	raw, present, err := exportJSON(args[1])
	if err != nil {
		return nil, err
	}
	if !present {
		raw = json.RawMessage(`null`)
	}
	if err := a.program.storage.set(key, raw); err != nil {
		return nil, err
	}
	return a.vm.ToValue(true), nil
}

func (a *contextAPI) storageDelete(args ...goja.Value) (goja.Value, error) {
	if err := a.storageAllowed(); err != nil {
		return nil, err
	}
	key, err := a.key(args)
	if err != nil {
		return nil, err
	}
	deleted, err := a.program.storage.delete(key)
	if err != nil {
		return nil, err
	}
	return a.vm.ToValue(deleted), nil
}

func (a *contextAPI) storageList(args ...goja.Value) (goja.Value, error) {
	if err := a.storageAllowed(); err != nil {
		return nil, err
	}
	keys, err := a.program.storage.list()
	if err != nil {
		return nil, err
	}
	return jsFromAny(a.vm, keys), nil
}

func (a *contextAPI) httpFetch(args ...goja.Value) (goja.Value, error) {
	if len(args) == 0 || goja.IsUndefined(args[0]) || goja.IsNull(args[0]) {
		return nil, invalidArgs("ctx.http.fetch: options are required")
	}
	raw, present, err := exportJSON(args[0])
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, invalidArgs("ctx.http.fetch: options are required")
	}
	var request fetchRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, invalidArgs("ctx.http.fetch: options are invalid: %v", err)
	}
	response, err := a.program.network.fetch(a.ctx, a.program.httpClient, request, a.program.maxResponse)
	if err != nil {
		return nil, err
	}
	raw, err = json.Marshal(response)
	if err != nil {
		return nil, err
	}
	return jsonValue(a.vm, raw)
}

func (a *contextAPI) storageAllowed() error {
	if a.program.storage == nil {
		return fmt.Errorf("%w: ctx.storage needs permissions.storage=true", channel.ErrPermission)
	}
	return nil
}

func (a *contextAPI) key(args []goja.Value) (string, error) {
	if len(args) == 0 || goja.IsUndefined(args[0]) || goja.IsNull(args[0]) {
		return "", invalidArgs("ctx.storage: key is required")
	}
	return strings.TrimSpace(args[0].String()), nil
}

func (a *contextAPI) payload(args []goja.Value) (json.RawMessage, error) {
	if len(args) == 0 || goja.IsUndefined(args[0]) || goja.IsNull(args[0]) {
		return json.RawMessage(`{}`), nil
	}
	raw, present, err := exportJSON(args[0])
	if err != nil {
		return nil, err
	}
	if !present || len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	if !json.Valid(raw) {
		return nil, invalidArgs("ctx: payload is not valid JSON")
	}
	return raw, nil
}

func (a *contextAPI) call(capability string, payload any) (goja.Value, error) {
	if a.program.options.Host == nil {
		return nil, errors.New("ctx: host is not available")
	}
	// json.Marshal returns []byte; the extension client would encode it as a
	// base64 string unless it is marked as raw JSON.
	if raw, ok := payload.([]byte); ok {
		payload = json.RawMessage(raw)
	}
	result, err := a.program.options.Host.CallHost(a.ctx, capability, payload)
	if err != nil {
		return nil, err
	}
	return jsonValue(a.vm, result)
}

func (a *contextAPI) sendMessage(target protocol.Conversation,
	segments []protocol.Segment) (goja.Value, error) {
	outbound := protocol.Outbound{Target: target, Segments: segments}
	payload, err := json.Marshal(outbound)
	if err != nil {
		return nil, err
	}
	return a.call("message.send", payload)
}

func (a *contextAPI) defaultTarget() (protocol.Conversation, error) {
	if a.invocation == nil {
		return protocol.Conversation{}, invalidArgs("ctx.reply: no invocation conversation; use ctx.send")
	}
	return a.invocation.Conversation, nil
}

func (a *contextAPI) conversation(value goja.Value) (protocol.Conversation, error) {
	exported, err := exportAny(value)
	if err != nil {
		return protocol.Conversation{}, err
	}
	target := protocol.Conversation{}
	switch typed := exported.(type) {
	case string:
		target.ID = strings.TrimSpace(typed)
		if a.invocation != nil {
			target.ChannelID = a.invocation.ChannelID
			target.ChatType = a.invocation.Conversation.ChatType
		}
	case map[string]any:
		raw, err := json.Marshal(typed)
		if err != nil {
			return protocol.Conversation{}, err
		}
		if err := json.Unmarshal(raw, &target); err != nil {
			return protocol.Conversation{}, invalidArgs("ctx.send: target: %v", err)
		}
	default:
		return protocol.Conversation{}, invalidArgs("ctx.send: target must be a conversation id or object")
	}
	if target.ChannelID == "" && a.invocation != nil {
		target.ChannelID = a.invocation.ChannelID
	}
	if target.ID == "" {
		return protocol.Conversation{}, invalidArgs("ctx.send: target.id is required")
	}
	if target.ChannelID == "" {
		return protocol.Conversation{}, invalidArgs("ctx.send: target.channelId is required")
	}
	if target.ChatType == "" && a.invocation != nil && target.ID == a.invocation.Conversation.ID {
		target.ChatType = a.invocation.Conversation.ChatType
	}
	return target, nil
}

func (a *contextAPI) segments(value goja.Value) ([]protocol.Segment, error) {
	exported, err := exportAny(value)
	if err != nil {
		return nil, err
	}
	switch typed := exported.(type) {
	case string:
		return textSegments(typed), nil
	case []any:
		return segmentsFromAny(typed)
	case map[string]any:
		if nested, ok := typed["segments"]; ok {
			return a.segments(jsFromAny(a.vm, nested))
		}
		raw, err := json.Marshal(typed)
		if err != nil {
			return nil, err
		}
		var segments []protocol.Segment
		if err := json.Unmarshal(raw, &segments); err != nil {
			return nil, invalidArgs("ctx: segment: %v", err)
		}
		return segments, nil
	default:
		return nil, invalidArgs("ctx: text or segments are required")
	}
}

func exportAny(value goja.Value) (any, error) {
	if value == nil || goja.IsUndefined(value) || goja.IsNull(value) {
		return nil, nil
	}
	return value.Export(), nil
}

// exportJSON converts a JS value into JSON. present is false for null and
// undefined so callers can distinguish "no result" from an explicit null.
func exportJSON(value goja.Value) ([]byte, bool, error) {
	if value == nil || goja.IsUndefined(value) || goja.IsNull(value) {
		return nil, false, nil
	}
	exported := value.Export()
	raw, err := json.Marshal(exported)
	if err != nil {
		return nil, false, fmt.Errorf("script: JSON encode result: %w", err)
	}
	return raw, true, nil
}

func jsonValue(vm *goja.Runtime, raw []byte) (goja.Value, error) {
	if len(raw) == 0 {
		return goja.Null(), nil
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	return jsFromAny(vm, decoded), nil
}

// jsFromAny builds native JS objects and arrays instead of goja's Go
// wrappers, so scripts can use ordinary methods such as Array.prototype.join
// and see JSON field names exactly as the host sent them.
func jsFromAny(vm *goja.Runtime, value any) goja.Value {
	switch typed := value.(type) {
	case nil:
		return goja.Null()
	case map[string]any:
		object := vm.NewObject()
		for key, item := range typed {
			_ = object.Set(key, jsFromAny(vm, item))
		}
		return object
	case []any:
		array := vm.NewArray()
		for index, item := range typed {
			_ = array.Set(strconv.Itoa(index), jsFromAny(vm, item))
		}
		return array
	case []string:
		array := vm.NewArray()
		for index, item := range typed {
			_ = array.Set(strconv.Itoa(index), item)
		}
		return array
	default:
		return vm.ToValue(typed)
	}
}

func jsonNumber(value any) (int64, bool) {
	switch typed := value.(type) {
	case float64:
		return int64(typed), true
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	}
	return 0, false
}
