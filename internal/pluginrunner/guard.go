package pluginrunner

import (
	"strconv"
	"strings"
)

// GuardEnvKey is the optional package hint that names fixed TCP ports a
// package needs (for example an adapter's platform core port). The host turns
// it into GuardSpec.Ports and never passes it to the child: it is a startup
// guard, not child configuration.
const GuardEnvKey = "RELAYBOT_GUARD_PORTS"

// ParseGuardPorts splits a guard-port hint on commas, semicolons or spaces.
// Values that are not a TCP port are ignored so a malformed package hint cannot
// block every start.
func ParseGuardPorts(value string) []string {
	fields := strings.FieldsFunc(value, func(r rune) bool {
		switch r {
		case ',', ';', ' ', '\t', '\n', '\r':
			return true
		}
		return false
	})
	ports := make([]string, 0, len(fields))
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		field = strings.TrimSpace(strings.TrimPrefix(field, ":"))
		if field == "" || seen[field] {
			continue
		}
		number, err := strconv.Atoi(field)
		if err != nil || number <= 0 || number > 65535 {
			continue
		}
		seen[field] = true
		ports = append(ports, field)
	}
	return ports
}
