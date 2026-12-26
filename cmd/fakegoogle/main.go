// Fakegoogle runs the fake Google for the browser tests.
package main

import (
	"log"
	"net/http"

	"trove/internal/fakegoogle"
)

func main() {
	google, accounts := fakegoogle.NewTogether("owner@example.com", "second@example.com")
	first, second := accounts[0], accounts[1]
	second.Limit = 100 << 30
	second.AddFile("tax 2025.pdf", []byte("numbers\n"))
	trip := first.AddFolder("Trip to Goa", "")
	first.AddFileIn(trip, "packing list.txt", []byte("sunscreen and a hat\n"))
	first.AddFile("notes.txt", []byte("remember the milk\n"))
	first.AddDoc("Budget", "https://docs.google.com/document/d/budget/edit")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(http.ResponseWriter, *http.Request) {})
	mux.Handle("/", google)
	log.Fatal(http.ListenAndServe("127.0.0.1:18081", mux))
}
