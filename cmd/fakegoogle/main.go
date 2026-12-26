// Fakegoogle runs the fake Google for the browser tests.
package main

import (
	"log"
	"net/http"

	"trove/internal/fakegoogle"
)

func main() {
	google := fakegoogle.New()
	trip := google.AddFolder("Trip to Goa", "")
	google.AddFileIn(trip, "packing list.txt", []byte("sunscreen and a hat\n"))
	google.AddFile("notes.txt", []byte("remember the milk\n"))
	google.AddDoc("Budget", "https://docs.google.com/document/d/budget/edit")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(http.ResponseWriter, *http.Request) {})
	mux.Handle("/", google)
	log.Fatal(http.ListenAndServe("127.0.0.1:18081", mux))
}
