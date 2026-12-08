package main

import "strings"

// hostArgsForDefault builds the host child's arguments for the default mode.
// It mirrors what --mode=host accepts from the command line, so the Windows
// desktop shell and an explicit host launch read the same relaybot.json.
// --demo-behavior and --demo-manifest-version are demo-process flags and are
// not part of the host path.
func hostArgsForDefault(configPath string) []string {
	args := []string{"--mode=host"}
	if path := strings.TrimSpace(configPath); path != "" {
		args = append(args, "--config="+path)
	}
	return args
}
