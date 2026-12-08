package web

import (
	"encoding/json"
	"net/http"
	"sort"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/store"
)

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "总览")
	data.Host = s.hostView()
	data.ChannelRows = s.dashboardChannels()
	data.ChannelsTotal = len(data.ChannelRows)
	for _, row := range data.ChannelRows {
		if channel.AccountState(row.State) == channel.AccountOnline {
			data.ChannelsOnline++
		}
	}
	data.Plugins = s.pluginViews()
	s.loadPluginAccess(r.Context(), data.Plugins)
	s.loadPluginCapabilities(r.Context(), data.Plugins)
	data.PluginsOnline = len(data.Plugins)
	s.render(w, "dashboard.html", data)
}

func (s *Server) handleStatusAPI(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	_ = session

	host := s.hostView()
	adapters := s.adapterViews()
	plugins := s.pluginViews()
	// 面板把安装记录合并进在线卡片；轮询接口必须给出同样的
	// installed/managed 口径，否则同一实例在面板上「已安装 · 托管」、
	// 在 /api/status 里却是外部进程。刚刚启动、尚未注册的进程也要一并上报，
	// 否则轮询看不到它。
	_, adapterStarting := s.loadAdapterInstalls(r.Context(), adapters)
	adapters = append(adapters, adapterStarting...)
	sort.Slice(adapters, func(i, j int) bool { return adapters[i].ID < adapters[j].ID })
	_, pluginStarting := s.loadPluginInstalls(r.Context(), plugins)
	plugins = append(plugins, pluginStarting...)
	sort.Slice(plugins, func(i, j int) bool { return plugins[i].ID < plugins[j].ID })
	// The status payload carries the same scope fields as the plugins page;
	// without this the polling clients see empty dataScope/sendScope even when
	// the host has an access row.
	s.loadPluginAccess(r.Context(), plugins)
	// PendingPermissions tells the polling script when the set of plugins still
	// waiting for a host-service decision changed, so the authorization dialog
	// appears without a manual refresh. A source that already counted them
	// wins; otherwise the console reads the capability rows itself.
	for index := range plugins {
		if plugins[index].PendingPermissions > 0 {
			continue
		}
		rows, err := s.store.ListPluginCapabilities(r.Context(), plugins[index].ID)
		if err != nil {
			continue
		}
		for _, row := range rows {
			if !row.Decided() {
				plugins[index].PendingPermissions++
			}
		}
	}
	channels := s.dashboardChannels()
	online := 0
	for _, row := range channels {
		if channel.AccountState(row.State) == channel.AccountOnline {
			online++
		}
	}
	payload := map[string]any{
		"host":             host,
		"adapterProcesses": adapters,
		"plugins":          plugins,
		"counts": map[string]int{
			"channels":       len(channels),
			"channelsOnline": online,
			"plugins":        len(plugins),
		},
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(payload)
}

func pageCount(total, pageSize int) int {
	if total <= 0 || pageSize <= 0 {
		return 0
	}
	return (total + pageSize - 1) / pageSize
}
