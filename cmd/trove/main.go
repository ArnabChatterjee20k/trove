// Trove shows several Google Drive accounts as one drive.
package main

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"trove/internal/server"
	"trove/internal/storage/gdrive"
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
	key, err := hex.DecodeString(os.Getenv("TROVE_KEY"))
	if err != nil || len(key) != 32 {
		return errors.New("set TROVE_KEY in .env to the output of: openssl rand -hex 32")
	}
	publicURL, err := url.Parse(cmp.Or(os.Getenv("PUBLIC_URL"), "http://localhost:8080"))
	if err != nil || publicURL.Host == "" {
		return errors.New("PUBLIC_URL must look like http://localhost:8080")
	}
	dataDir := cmp.Or(os.Getenv("DATA_DIR"), "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	data, err := store.Open(ctx, filepath.Join(dataDir, "trove.db"), key)
	if err != nil {
		return err
	}
	defer func() { _ = data.Close() }()

	app, err := fs.Sub(web.Dist, "dist")
	if err != nil {
		return err
	}
	config := server.Config{App: app, Store: data, Password: password, Now: time.Now, PublicURL: publicURL, ThumbnailTime: 10 * time.Second, Wait: gdrive.Wait, Background: ctx, CopyEvery: time.Hour}
	if id, secret := os.Getenv("GOOGLE_CLIENT_ID"), os.Getenv("GOOGLE_CLIENT_SECRET"); id != "" && secret != "" {
		config.Google = gdrive.NewProvider(gdrive.ProviderConfig{
			ClientID: id, ClientSecret: secret,
			RedirectURL: publicURL.JoinPath("/api/google/callback").String(),
			FakeURL:     os.Getenv("FAKE_GOOGLE_URL"),
			Now:         time.Now,
		})
	}
	srv := &http.Server{
		Addr:              cmp.Or(os.Getenv("LISTEN"), ":8080"),
		Handler:           server.New(config),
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
