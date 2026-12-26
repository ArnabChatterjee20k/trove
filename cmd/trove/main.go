// Trove shows several Google Drive accounts as one drive.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"trove/internal/server"
	"trove/internal/store"
	"trove/web"
)

const minPassword = 12

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	password := os.Getenv("TROVE_PASSWORD")
	if len(password) < minPassword {
		return fmt.Errorf("set TROVE_PASSWORD in .env to at least %d characters", minPassword)
	}
	dataDir := cmp.Or(os.Getenv("DATA_DIR"), "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	data, err := store.Open(ctx, filepath.Join(dataDir, "trove.db"))
	if err != nil {
		return err
	}
	defer func() { _ = data.Close() }()

	app, err := fs.Sub(web.Dist, "dist")
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cmp.Or(os.Getenv("LISTEN"), ":8080"),
		Handler:           server.New(server.Config{App: app, Store: data, Password: password, Now: time.Now}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	log.Printf("Trove is listening on %s", srv.Addr)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// ctx is already done, so shutting down needs its own deadline.
	deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(deadline); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}
