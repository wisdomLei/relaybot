package logging

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
)

type CloseFunc func() error

func New(logDir string) (*slog.Logger, CloseFunc, error) {
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, nil, err
	}
	path := filepath.Join(logDir, "relaybot.log")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, err
	}
	writer := io.Writer(file)
	if stat, statErr := os.Stderr.Stat(); statErr == nil && stat.Mode()&os.ModeCharDevice != 0 {
		writer = io.MultiWriter(file, os.Stderr)
	}
	handler := slog.NewJSONHandler(writer, &slog.HandlerOptions{Level: slog.LevelInfo})
	return slog.New(handler), file.Close, nil
}
