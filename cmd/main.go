package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"static-site-hosting/middleware"
	"static-site-hosting/routes"
	"static-site-hosting/services"
)

// config holds everything the server needs. Tests build their own, with temp
// folders and a random port, and run the exact same code as production.
type config struct {
	Addr    string // address to listen on, e.g. ":8080"
	DBPath  string // SQLite database file
	DataDir string // folder holding each deployment's files
	APIKey  string // required on management requests; see routes/auth.go
	// KeepDeployments is how many recent deployments each site keeps for
	// rollback (plus the live one); 0 keeps everything.
	KeepDeployments int

	// ReadHeaderTimeout closes connections that send their request headers too
	// slowly. Without it, a client can hold a connection open forever by
	// trickling bytes ("Slowloris"), and enough of them exhaust the server.
	ReadHeaderTimeout time.Duration
	// ReadTimeout and WriteTimeout bound a whole request. They are generous
	// because an upload can be up to 50 MB on a slow connection.
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	// IdleTimeout closes keep-alive connections that sit unused.
	IdleTimeout time.Duration
	// ShutdownTimeout is how long in-flight requests get to finish on shutdown.
	ShutdownTimeout time.Duration
}

func defaultConfig() config {
	return config{
		Addr:              ":8080",
		KeepDeployments:   routes.DefaultKeepDeployments,
		DBPath:            "./db/database.db",
		DataDir:           "./data",
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		ShutdownTimeout:   30 * time.Second,
	}
}

func main() {
	cfg := defaultConfig()
	flag.StringVar(&cfg.Addr, "addr", cfg.Addr, "address to listen on")
	flag.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database file")
	flag.StringVar(&cfg.DataDir, "data", cfg.DataDir, "folder for deployment files")
	// Prefer the API_KEY environment variable: a flag's value is visible to
	// other users on the machine in the process list (ps).
	flag.StringVar(&cfg.APIKey, "api-key", os.Getenv("API_KEY"), "API key for the management endpoints (default: $API_KEY)")
	flag.IntVar(&cfg.KeepDeployments, "keep", cfg.KeepDeployments, "recent deployments to keep per site, plus the live one (0 = keep all)")
	flag.Parse()

	// Secure by default: never run the management API without a key.
	if cfg.APIKey == "" {
		cfg.APIKey = generateAPIKey()
		log.Printf("No API key set (API_KEY or -api-key). Generated one for this run:\n\n    %s\n", cfg.APIKey)
	}

	// Ctrl+C (SIGINT) or a stop request from a process manager (SIGTERM)
	// cancels ctx, which starts a graceful shutdown.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cfg, nil); err != nil {
		log.Fatal(err)
	}
}

// run starts the server and blocks until ctx is cancelled, then shuts down
// gracefully. ready, if not nil, is called with the address once the server
// is listening (tests use it to learn the random port).
func run(ctx context.Context, cfg config, ready func(addr string)) error {
	if cfg.APIKey == "" {
		return errors.New("an API key is required")
	}

	// The starter deleted the database on every start. It is now kept, because the
	// site files on disk also persist and a hosting platform should survive restarts.
	// OpenDB creates the db folder if needed and applies the SQLite settings
	// (foreign keys, busy timeout, WAL); the tests use the same function.
	db, err := services.OpenDB(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer db.Close()

	// Create the sites and deployments tables if they don't exist yet.
	store, err := services.NewStore(db)
	if err != nil {
		return fmt.Errorf("setting up database: %w", err)
	}
	storage := services.NewStorage(cfg.DataDir)

	// Recover from a previous crash before accepting requests: no upload can
	// be running yet, so leftovers are from uploads that were interrupted.
	if err := recoverInterruptedUploads(store, storage); err != nil {
		return fmt.Errorf("recovering interrupted uploads: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/hello-world", routes.HelloWorldHandler)
	api := routes.NewAPI(store, storage, cfg.APIKey)
	api.KeepDeployments = cfg.KeepDeployments
	api.Register(mux)

	srv := &http.Server{
		Handler:           middleware.LoggingMiddleware(mux),
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", cfg.Addr, err)
	}
	log.Printf("Server starting on %s", ln.Addr())
	if ready != nil {
		ready(ln.Addr().String())
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case err := <-serveErr:
		return err // the server failed on its own
	case <-ctx.Done():
	}

	// Graceful shutdown: stop accepting new connections, let requests already
	// in progress (such as an upload) finish, then close. Requests still running
	// after ShutdownTimeout are cut off.
	log.Println("Shutting down: finishing in-flight requests...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutting down: %w", err)
	}
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Println("Server stopped")
	return nil
}

// recoverInterruptedUploads marks deployments stuck at "uploading" as failed
// and deletes half-written temp folders, so the history is honest and no
// partial files are left on disk.
func recoverInterruptedUploads(store *services.Store, storage *services.Storage) error {
	failed, err := store.FailInterruptedUploads()
	if err != nil {
		return err
	}
	removed, err := storage.RemoveTempDirs()
	if err != nil {
		return err
	}
	if failed > 0 || removed > 0 {
		log.Printf("Recovered from interrupted uploads: %d marked failed, %d temp folders removed", failed, removed)
	}
	return nil
}

// generateAPIKey returns 32 random bytes as hex: far too many to guess.
func generateAPIKey() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		log.Fatalf("generating API key: %v", err)
	}
	return hex.EncodeToString(b)
}
