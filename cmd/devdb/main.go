// Command devdb starts a throwaway PostgreSQL server (via embedded-postgres)
// for local development and prints its DSN. Data lives under .devdb/ in the
// current directory and survives restarts. Stop with Ctrl+C.
//
// Not for production: the binary downloads the PostgreSQL distribution from
// Maven Central on first run and caches it under ~/.embedded-postgres-go.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
)

func main() {
	port := flag.Uint("port", 54329, "TCP port to listen on")
	dir := flag.String("dir", ".devdb", "directory for data and runtime files")
	flag.Parse()

	abs, err := filepath.Abs(*dir)
	if err != nil {
		log.Fatal(err)
	}
	cfg := embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V17).
		Port(uint32(*port)).
		Database("aichat").
		Username("aichat").
		Password("aichat").
		DataPath(filepath.Join(abs, "data")).
		RuntimePath(filepath.Join(abs, "runtime")).
		BinariesPath(filepath.Join(abs, "bin")).
		Logger(os.Stderr)

	pg := embeddedpostgres.NewDatabase(cfg)
	if err := pg.Start(); err != nil {
		log.Fatalf("start embedded postgres: %v", err)
	}
	fmt.Printf("DATABASE_URL=postgres://aichat:aichat@localhost:%d/aichat?sslmode=disable\n", *port)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	if err := pg.Stop(); err != nil {
		log.Fatalf("stop embedded postgres: %v", err)
	}
}
