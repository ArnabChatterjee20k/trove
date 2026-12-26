// Fakegoogle runs the fake Google for the browser tests.
package main

import (
	"log"
	"net/http"

	"trove/internal/fakegoogle"
)

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(http.ResponseWriter, *http.Request) {})
	mux.Handle("/", fakegoogle.New())
	log.Fatal(http.ListenAndServe("127.0.0.1:18081", mux))
}
