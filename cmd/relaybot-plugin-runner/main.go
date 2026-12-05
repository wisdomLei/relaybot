// Command relaybot-plugin-runner is the local process supervisor for installed
// plugins. The host writes an install record and asks this runner to
// start/stop/restart the package.
//
// The real logic lives in internal/app so `relaybot --mode=runner` can run the
// same supervisor without duplicating startup.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"relaybot/internal/app"
)

func main() {
	if err := app.RunRunner(context.Background()); err != nil {
		slog.Error("relaybot-plugin-runner exited", "error", err)
		if errors.Is(err, app.ErrInvalidConfig) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}
