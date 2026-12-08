package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/pluginpkg"
)

// specDocument is the JSON shape of `relaybot spec --json`: the identifier and
// trigger rules the plugin SDK turns into JSON Schema. The strings here are the
// same constants the host validates with, so a generated schema cannot drift.
type specDocument struct {
	HostCommit string       `json:"hostCommit"`
	Patterns   specPatterns `json:"patterns"`
	Trigger    specTrigger  `json:"trigger"`
}

type specPatterns struct {
	PluginID string `json:"pluginId"`
	ToolName string `json:"toolName"`
	Semver   string `json:"semver"`
}

// specTrigger describes a rule that is not expressible as one regular
// expression: the host classifies whitespace with Unicode rules, while RE2's \s
// is ASCII-only, so the trigger is exported as a rule instead of a pattern that
// would silently disagree at the edges.
type specTrigger struct {
	Reserved []string `json:"reserved"`
	Rule     string   `json:"rule"`
	Match    string   `json:"match"`
}

func runSpec(args []string) error {
	return writeSpec(os.Stdout, args)
}

func writeSpec(w io.Writer, args []string) error {
	flags := flag.NewFlagSet("spec", flag.ContinueOnError)
	flags.SetOutput(w)
	asJSON := flags.Bool("json", false, "print the spec document as JSON")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", flags.Args())
	}
	document := newSpecDocument()
	if *asJSON {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		return encoder.Encode(document)
	}
	fmt.Fprintf(w, "plugin id   %s\n", document.Patterns.PluginID)
	fmt.Fprintf(w, "tool name   %s\n", document.Patterns.ToolName)
	fmt.Fprintf(w, "version     %s\n", document.Patterns.Semver)
	fmt.Fprintf(w, "trigger     %s\n", document.Trigger.Rule)
	fmt.Fprintf(w, "reserved    %v\n", document.Trigger.Reserved)
	return nil
}

func newSpecDocument() specDocument {
	return specDocument{
		HostCommit: hostCommit(),
		Patterns: specPatterns{
			PluginID: protocol.PluginIDPattern,
			ToolName: protocol.ToolNamePattern,
			Semver:   pluginpkg.SemverPattern,
		},
		Trigger: specTrigger{
			Reserved: append([]string(nil), protocol.ReservedTriggers...),
			Rule:     "single token: no whitespace by Go's Unicode whitespace rules, and not one of the reserved tokens",
			Match:    "after trimming leading whitespace, the first whitespace-delimited token of the message body must equal the trigger exactly; the remainder, with leading whitespace trimmed, is ctx.args",
		},
	}
}
