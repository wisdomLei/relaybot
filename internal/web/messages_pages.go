package web

import (
	"net/http"
	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/internal/store"
	"strconv"
	"strings"
	"time"
)

type messageOption struct {
	ID     string
	Title  string
	Search string
}

const messagePageSize = 100

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "消息")
	query := r.URL.Query()
	filter := messageFilter(r)
	// The page opens on today's messages; both date boxes can still be edited
	// or typed over.
	if strings.TrimSpace(query.Get("from")) == "" && strings.TrimSpace(query.Get("to")) == "" {
		now := time.Now()
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
		filter.From = today
		filter.To = today.Add(24 * time.Hour)
	}
	page := 1
	if parsed, err := strconv.Atoi(strings.TrimSpace(query.Get("page"))); err == nil && parsed > 0 {
		page = parsed
	}
	filter.Limit = messagePageSize
	filter.Offset = (page - 1) * messagePageSize
	data.Filter = filter
	data.MessageFrom = filter.From.Local().Format("2006-01-02")
	if !filter.To.IsZero() {
		data.MessageTo = filter.To.Add(-24 * time.Hour).Local().Format("2006-01-02")
	}
	data.MessageFiltered = filter.ChannelID != "" || filter.ConversationID != "" ||
		filter.SenderID != "" || filter.Query != ""
	data.ChannelOptions = s.channelOptions()
	total, err := s.store.CountMessages(r.Context(), filter)
	if err != nil {
		data.Error = s.publicError(err)
	}
	data.MessageTotal = total
	data.MessagePage = page
	data.MessagePages = pageCount(total, messagePageSize)
	if page > 1 {
		data.MessagePrevURL = messagePageURL(r, page-1)
	}
	if page < data.MessagePages {
		data.MessageNextURL = messagePageURL(r, page+1)
	}
	messages, err := s.store.SearchMessages(r.Context(), filter)
	if err != nil {
		data.Error = s.publicError(err)
	}
	data.Messages = messages
	// Media is parsed once here rather than in the template: an unparsable
	// SegmentsJSON must skip that row's media, never break the page.
	data.MessageMedia = make([][]mediaView, len(messages))
	for index := range messages {
		data.MessageMedia[index] = messageMedia(messages[index].SegmentsJSON)
	}
	if conversations, err := s.store.MessageConversationOptions(r.Context(), 500); err == nil {
		for _, item := range conversations {
			title := item.Name
			if title == "" {
				title = item.ID
			}
			data.ConversationOptions = append(data.ConversationOptions, messageOption{
				ID: item.ID, Title: title, Search: strings.TrimSpace(title + " " + item.ID),
			})
		}
	}
	if senders, err := s.store.MessageSenderOptions(r.Context(), 500); err == nil {
		for _, item := range senders {
			title := item.Name
			if title == "" {
				title = item.ID
			}
			data.SenderOptions = append(data.SenderOptions, messageOption{
				ID: item.ID, Title: title, Search: strings.TrimSpace(title + " " + item.ID),
			})
		}
	}
	s.render(w, "messages.html", data)
}

func messagePageURL(r *http.Request, page int) string {
	values := r.URL.Query()
	values.Del("page")
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	target := "/messages"
	if encoded := values.Encode(); encoded != "" {
		target += "?" + encoded
	}
	return target
}

func (s *Server) handleMessagesExport(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	_ = session
	filter := messageFilter(r)
	filter.Limit = 0
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="relaybot-messages.csv"`)
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	if err := s.store.ExportMessagesCSV(r.Context(), filter, w); err != nil {
		s.logger.Warn("export messages", "error", err)
	}
}

func messageFilter(r *http.Request) domain.MessageFilter {
	query := r.URL.Query()
	filter := domain.MessageFilter{
		ChannelID:      strings.TrimSpace(query.Get("channel")),
		ConversationID: strings.TrimSpace(query.Get("conversation")),
		SenderID:       strings.TrimSpace(query.Get("sender")),
		Query:          strings.TrimSpace(query.Get("q")),
	}
	if limit, err := strconv.Atoi(query.Get("limit")); err == nil && limit > 0 {
		filter.Limit = limit
	}
	if offset, err := strconv.Atoi(query.Get("offset")); err == nil && offset > 0 {
		filter.Offset = offset
	}
	if from, err := time.ParseInLocation("2006-01-02", query.Get("from"), time.Local); err == nil {
		filter.From = from
	}
	if to, err := time.ParseInLocation("2006-01-02", query.Get("to"), time.Local); err == nil {
		filter.To = to.Add(24 * time.Hour)
	}
	return filter
}
