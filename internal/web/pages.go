package web

import (
	"net/http"
	"sort"
	"strings"

	"github.com/wisdomLei/relaybot/internal/store"
)

// handleAdapters renders one card per live adapter process. Channel blocks
// inside a card carry the account state the adapter reported.
func (s *Server) handleAdapters(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "适配器")
	data.AdapterProcesses = s.adapterViews()
	// A runner process that is up but has not registered yet is still an
	// online process; merge it into the same list so starting an adapter from
	// the panel shows it without a manual refresh.
	installs, starting := s.loadAdapterInstalls(r.Context(), data.AdapterProcesses)
	data.AdapterInstalls = installs
	data.AdapterProcesses = append(data.AdapterProcesses, starting...)
	sort.Slice(data.AdapterProcesses, func(i, j int) bool {
		return data.AdapterProcesses[i].ID < data.AdapterProcesses[j].ID
	})
	if s.adapterController != nil {
		data.AdapterRunnerAvailable = s.adapterController.RunnerConfigured()
	}
	data.LoginFlows = s.loginFlowsFor()
	settings, err := s.store.ListSettings(r.Context())
	if err != nil {
		data.Error = s.publicError(err)
	}
	for index := range data.AdapterProcesses {
		process := &data.AdapterProcesses[index]
		for channelIndex := range process.Channels {
			view := &process.Channels[channelIndex]
			prefix := "channel." + view.ID + "."
			view.Owner = settings[prefix+"owner"]
			view.Mode = strings.TrimSpace(settings[prefix+"mode"])
			view.ModeLabel = channelModeLabel(view.Mode)
			view.OwnerOptions = s.channelOwnerOptions(r.Context(), view.ID)
		}
	}
	s.render(w, "adapters.html", data)
}

// handlePlugins renders one expandable card per online plugin: status and
// manifest, host services, settings and conversation access.
func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "插件")
	data.Plugins = s.pluginViews()
	s.loadPluginAccess(r.Context(), data.Plugins)
	s.loadPluginCapabilities(r.Context(), data.Plugins)
	s.loadPluginSettings(r.Context(), data.Plugins)
	pluginInstalls, pluginStarting := s.loadPluginInstalls(r.Context(), data.Plugins)
	data.PluginInstalls = pluginInstalls
	data.Plugins = append(data.Plugins, pluginStarting...)
	sort.Slice(data.Plugins, func(i, j int) bool { return data.Plugins[i].ID < data.Plugins[j].ID })
	for index := range data.Plugins {
		// A runner process that has not registered is not online for page
		// purposes; its stored rows stay visible but disabled.
		view := &data.Plugins[index]
		view.Pages = s.pluginPageViews(r.Context(), view.ID, view.Registered)
	}
	for index := range data.PluginInstalls {
		data.PluginInstalls[index].Pages = s.pluginPageViews(r.Context(), data.PluginInstalls[index].ID, false)
	}
	s.loadPluginToolGrants(r.Context(), data.Plugins)
	data.PluginsOnline = len(data.Plugins)
	if s.pluginController != nil {
		data.PluginRunnerAvailable = s.pluginController.RunnerConfigured()
	}
	data.AccessConvs = s.conversationOptions(r.Context())
	s.render(w, "plugins.html", data)
}
