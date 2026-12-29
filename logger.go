package main

import (
	"os"
	"strings"

	"github.com/rs/zerolog"
)

func newLogger(cfg LoggingConfig) (zerolog.Logger, error) {
	level, err := zerolog.ParseLevel(cfg.Level)
	if err != nil {
		level = zerolog.InfoLevel
	}
	zerolog.SetGlobalLevel(level)

	// stdout carries the MCP protocol, so logs only ever go to stderr.
	output := os.Stderr

	var logger zerolog.Logger
	switch cfg.Format {
	case "json":
		logger = zerolog.New(output).With().Timestamp().Logger()
	case "console":
		logger = zerolog.New(zerolog.ConsoleWriter{
			Out:        output,
			TimeFormat: "15:04:05",
			NoColor:    isNoColor(),
		}).With().Timestamp().Logger()
	default:
		logger = zerolog.New(zerolog.ConsoleWriter{
			Out:        output,
			TimeFormat: "15:04:05",
			NoColor:    isNoColor(),
		}).With().Timestamp().Logger()
	}

	return logger, nil
}

func isNoColor() bool {
	return os.Getenv("NO_COLOR") != "" ||
		os.Getenv("TERM") == "dumb" ||
		!strings.Contains(os.Getenv("TERM"), "color")
}
