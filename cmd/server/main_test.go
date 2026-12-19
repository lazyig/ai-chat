package main

import (
	"bytes"
	"log"
	"log/slog"
	"strings"
	"testing"
)

func TestDropNoise(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	defer slog.SetDefault(prev)
	slog.SetDefault(slog.New(dropNoise{slog.NewJSONHandler(&buf, nil)}))
	log.Printf("Error %v", "context canceled") // what genai does on a stopped stream
	log.Printf("Error %v", "stopped by the user")
	log.Printf("Error %v", "unexpected EOF")
	slog.Info("kept")
	out := buf.String()
	if strings.Contains(out, "context canceled") || strings.Contains(out, "stopped by the user") || !strings.Contains(out, "unexpected EOF") || !strings.Contains(out, "kept") {
		t.Fatalf("log output:\n%s", out)
	}
}
