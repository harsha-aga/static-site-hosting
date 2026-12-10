package main

import (
	"log"
	"net/http"

	"static-site-hosting/middleware"
	"static-site-hosting/routes"
	"static-site-hosting/services"
)

func main() {
	// Setup and connect to the database.
	// The starter deleted the database on every start. It is now kept, because the
	// site files on disk also persist and a hosting platform should survive restarts.
	// OpenDB creates the db folder if needed and applies the SQLite settings
	// (foreign keys, busy timeout, WAL); the tests use the same function.
	db, err := services.OpenDB("./db/database.db")
	if err != nil {
		log.Fatalf("Error opening database: %v", err)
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
