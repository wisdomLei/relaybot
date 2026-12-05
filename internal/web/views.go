package web

import "strings"

// navKey normalises a request path to the sidebar entry that should be
// highlighted. Mounted adapter pages live under /adapters/{id}; they keep the
// adapters entry active.
func navKey(path string) string {
	switch path {
	case "/", "":
		return "dashboard"
	case "/messages":
		return "messages"
	case "/adapters":
		return "adapters"
	case "/plugins":
		return "plugins"
	case "/access":
		return "access"
	case "/audit":
		return "audit"
	case "/logs":
		return "logs"
	case "/data":
		return "data"
	}
	if strings.HasPrefix(path, "/adapters/") {
		return "adapters"
	}
	return ""
}
