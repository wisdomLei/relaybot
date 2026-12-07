package web

import (
	"net/http"
	"strings"

	"relaybot/internal/store"
)

// handleAdapters renders one card per live adapter process. Channel blocks
// inside a card carry the account state the adapter reported.
func (s *Server) handleAdapters(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "适配器")
	data.AdapterProcesses = s.adapterViews()
	data.AdapterInstalls = s.loadAdapterInstalls(r.Context(), data.AdapterProcesses)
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
	data.PluginsOnline = len(data.Plugins)
	data.PluginInstalls = s.loadPluginInstalls(r.Context(), data.Plugins)
	if s.pluginController != nil {
		data.PluginRunnerAvailable = s.pluginController.RunnerConfigured()
	}
	data.AccessConvs = s.conversationOptions(r.Context())
	s.render(w, "plugins.html", data)
}
