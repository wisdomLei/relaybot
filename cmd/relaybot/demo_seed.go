package main

import (
	"context"
	"flag"
	"fmt"

	"relaybot/internal/demo"
)

// runDemoSeed implements the demo-only "demo-seed" subcommand. It fills an
// isolated data directory with installed packages, access rows, messages and
// audit records so the panel can be previewed with realistic content. It is
// deliberately not part of the normal host flow and refuses production paths.
func runDemoSeed(args []string) error {
	flags := flag.NewFlagSet("demo-seed", flag.ContinueOnError)
	dataDir := flags.String("data-dir", "", "isolated demo data directory (required; never the production data directory)")
	exePath := flags.String("exe", "", "executable to install as the demo adapter/plugin entry (default: this executable)")
	adminUser := flags.String("admin-user", "admin", "demo administrator user name")
	adminPassword := flags.String("admin-password", "", "demo administrator password (default: a fixed demo password)")
	overwrite := flags.Bool("overwrite", false, "reseed even when the demo database already exists")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", flags.Args())
	}
	if *dataDir == "" {
		return fmt.Errorf("--data-dir is required")
	}
	_, err := demo.Seed(context.Background(), demo.SeedOptions{
		DataDir:       *dataDir,
		ExePath:       *exePath,
		AdminUser:     *adminUser,
		AdminPassword: *adminPassword,
		Overwrite:     *overwrite,
	})
	return err
}
