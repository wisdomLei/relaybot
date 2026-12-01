package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/golemwx/sdk/capability"

	"relaybot/internal/domain"
)

const maxAdminEntries = 200
const maxAdminBatch = 100
const maxAdminHTMLBytes = 200 << 10

// handleAdmin implements the generic relaybot.plugin.admin.v1 capability used by
// the web console. Actions: scopes, entries, approve, reject, delete, tags.
func (a *Archive) handleAdmin(ctx context.Context, payload []byte) (capability.Result, error) {
	var request domain.AdminRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		return adminResult(domain.AdminResponse{Error: "无法解析控制台请求"})
	}
	store, err := a.archiveStore()
	if err != nil {
		return adminResult(domain.AdminResponse{Error: "史官存储暂时不可用"})
	}
	actor := nonEmpty(strings.TrimSpace(request.Actor), "控制台")
	response := domain.AdminResponse{OK: true}
	switch request.Action {
	case "scopes":
		response.Scopes = store.Scopes()
		response.Tags = store.Tags()
	case "entries":
		entries := store.All(request.Scope, request.Status, request.Tag)
		response.Total = len(entries)
		offset := request.Offset
		if offset < 0 {
			offset = 0
		}
		if offset > len(entries) {
			offset = len(entries)
		}
		limit := request.Limit
		if limit <= 0 {
			limit = 100
		}
		if limit > maxAdminEntries {
			limit = maxAdminEntries
		}
		end := offset + limit
		if end > len(entries) {
			end = len(entries)
		}
		views := make([]domain.AdminEntryView, 0, end-offset)
		for _, entry := range entries[offset:end] {
			views = append(views, entryView(entry))
		}
		response.Entries = views
	case "approve", "reject", "delete":
		ids := adminIDs(request)
		if len(ids) == 0 {
			response.Error = "缺少记录编号"
			break
		}
		if len(ids) > maxAdminBatch {
			response.Error = fmt.Sprintf("一次最多处理 %d 条记录", maxAdminBatch)
			break
		}
		changed, skipped := 0, 0
		var lastErr error
		for _, id := range ids {
			var err error
			switch request.Action {
			case "approve":
				_, err = store.Decide(id, statusApproved, actor)
			case "reject":
				_, err = store.Decide(id, statusRejected, actor)
			case "delete":
				_, err = store.Delete(id)
			}
			if err != nil {
				skipped++
				lastErr = err
				continue
			}
			changed++
		}
		response.Changed = changed
		response.Skipped = skipped
		verb := map[string]string{"approve": "批准", "reject": "拒绝", "delete": "删除"}[request.Action]
		if len(ids) == 1 {
			if changed == 1 {
				response.Message = fmt.Sprintf("已%s #%s", verb, ids[0])
			} else {
				response.Error = adminError(lastErr)
			}
			break
		}
		if changed == 0 {
			response.Error = "没有可处理的记录"
			break
		}
		response.Message = fmt.Sprintf("已%s %d 条记录", verb, changed)
		if skipped > 0 {
			response.Message += fmt.Sprintf("，跳过 %d 条", skipped)
		}
	case "tags":
		id := strings.TrimSpace(strings.TrimPrefix(request.ID, "#"))
		if id == "" {
			response.Error = "缺少记录编号"
			break
		}
		entry, err := store.SetTags(id, request.Tags, actor)
		if err != nil {
			response.Error = adminError(err)
			break
		}
		response.Message = fmt.Sprintf("已更新 #%s 的标签：%s", entry.ID, strings.Join(entry.Tags, " / "))
	case "ui":
		html, err := a.renderConsole(ctx, store, request.Query)
		if err != nil {
			response.Error = err.Error()
			break
		}
		response.HTML = html
	default:
		response.OK = false
		response.Error = "未知的控制台操作"
	}
	if response.Error != "" {
		response.OK = false
	}
	if len(response.HTML) > maxAdminHTMLBytes {
		response.HTML = ""
		response.OK = false
		response.Error = "工作台页面过大，请刷新或减少每页记录数"
	}
	return adminResult(response)
}

func adminIDs(request domain.AdminRequest) []string {
	values := make([]string, 0, len(request.IDs)+1)
	values = append(values, request.ID)
	values = append(values, request.IDs...)
	ids := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "#"))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

func adminError(err error) string {
	switch {
	case err == nil:
		return "操作失败"
	case errors.Is(err, fs.ErrNotExist):
		return "记录不存在"
	case errors.Is(err, ErrNotPending):
		return "记录不是待审批状态"
	default:
		return err.Error()
	}
}

func adminResult(response domain.AdminResponse) (capability.Result, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	// The self-rendered console ships HTML in the response. Default escaping
	// turns every "<" into < and multiplies the payload size.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(response); err != nil {
		return capability.Result{}, err
	}
	return capability.Result{ContentType: "application/json", Payload: buffer.Bytes()}, nil
}
