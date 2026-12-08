package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"text/tabwriter"

	"github.com/wisdomLei/relaybot/internal/hostlimits"
)

// limitsDocument is the JSON shape of `relaybot limits --json`. It is the
// machine-readable half of the v1 limits contract: the plugin SDK diffs its
// author-facing table against this build instead of hand-copying numbers.
type limitsDocument struct {
	HostCommit string             `json:"hostCommit"`
	Entries    []hostlimits.Entry `json:"entries"`
}

func runLimits(args []string) error {
	return writeLimits(os.Stdout, args)
}

func writeLimits(w io.Writer, args []string) error {
	flags := flag.NewFlagSet("limits", flag.ContinueOnError)
	flags.SetOutput(w)
	asJSON := flags.Bool("json", false, "print the limits document as JSON")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", flags.Args())
	}
	document := limitsDocument{HostCommit: hostCommit(), Entries: hostlimits.Entries()}
	if *asJSON {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		return encoder.Encode(document)
	}
	table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "ID\tVALUE\tUNIT")
	for _, entry := range document.Entries {
		fmt.Fprintf(table, "%s\t%d\t%s\n", entry.ID, entry.Value, entry.Unit)
	}
	return table.Flush()
}

// hostCommit returns the VCS revision the Go toolchain stamped into this
// binary, or "" when the build carries no VCS information (for example a build
// from an unpacked source archive).
func hostCommit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return ""
}
