package main

import (
	"flag"
	"reflect"
	"testing"
)

// TestHostArgsForDefaultPassesConfig covers the Windows default entry's
// argument forwarding: the host child must receive --config so it reads the
// same relaybot.json a --mode=host launch would.
func TestHostArgsForDefaultPassesConfig(t *testing.T) {
	cases := []struct {
		configPath string
		want       []string
	}{
		{configPath: "", want: []string{"--mode=host"}},
		{configPath: "   ", want: []string{"--mode=host"}},
		{configPath: "relaybot.json", want: []string{"--mode=host", "--config=relaybot.json"}},
		{configPath: `configs\custom.json`, want: []string{"--mode=host", `--config=configs\custom.json`}},
	}
	for _, testCase := range cases {
		got := hostArgsForDefault(testCase.configPath)
		if !reflect.DeepEqual(got, testCase.want) {
			t.Fatalf("hostArgsForDefault(%q) = %v, want %v", testCase.configPath, got, testCase.want)
		}
	}
}

// TestHostArgsForDefaultParseAsHostFlags parses the forwarded arguments with the
// same flags --mode=host defines, proving the forwarding is not just a string
// prefix match.
func TestHostArgsForDefaultParseAsHostFlags(t *testing.T) {
	flags := flag.NewFlagSet("relaybot", flag.ContinueOnError)
	mode := flags.String("mode", "", "")
	configPath := flags.String("config", "", "")
	demoBehavior := flags.String("demo-behavior", "", "")
	demoManifest := flags.String("demo-manifest-version", "", "")
	if err := flags.Parse(hostArgsForDefault("configs/custom.json")); err != nil {
		t.Fatalf("parse forwarded host args: %v", err)
	}
	if *mode != "host" {
		t.Fatalf("mode = %q, want host", *mode)
	}
	if *configPath != "configs/custom.json" {
		t.Fatalf("config = %q, want configs/custom.json", *configPath)
	}
	if *demoBehavior != "" || *demoManifest != "" {
		t.Fatalf("demo flags must not be forwarded: behavior=%q manifest=%q", *demoBehavior, *demoManifest)
	}
}
