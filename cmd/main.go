package main

import (
	"database/sql"
	"log"
	"net/http"
	"os"

	_ "github.com/mattn/go-sqlite3"

	"static-site-hosting/middleware"
	"static-site-hosting/routes"
	"static-site-hosting/services"
)

func main() {
	// Setup and connect to the database.
	// The starter deleted the database on every start. It is now kept, because the
	// site files on disk also persist and a hosting platform should survive restarts.
	if err := os.MkdirAll("./db", 0o755); err != nil {
		log.Fatalf("Error creating db folder: %v", err)
	}

	// _foreign_keys=on makes SQLite enforce deployments.site_name REFERENCES sites(name).
	db, err := sql.Open("sqlite3", "./db/database.db?_foreign_keys=on")
	if err != nil {
		log.Fatal(err)
	}

	defer db.Close()

	// Create the sites and deployments tables if they don't exist yet.
	store, err := services.NewStore(db)
	if err != nil {
		log.Fatalf("Error setting up database: %v", err)
	}
	// Deployment files live on disk at ./data/{site}/{deploymentID}/.
	storage := services.NewStorage("./data")

	mux := http.NewServeMux()
	mux.HandleFunc("/hello-world", routes.HelloWorldHandler)
	routes.NewAPI(store, storage).Register(mux)

	wrappedMux := middleware.LoggingMiddleware(mux)

	log.Println("Server starting on :8080")
	log.Fatal(http.ListenAndServe(":8080", wrappedMux))
}
