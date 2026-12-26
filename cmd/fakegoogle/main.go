// Fakegoogle runs the fake Google for the browser tests.
package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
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
	notes := first.AddFile("notes.txt", []byte("remember the bread\n"))
	first.Replace(notes, []byte("remember the milk\n"))
	for i := range 6 {
		first.AddPicture(trip, fmt.Sprintf("beach %d.png", i+1), picture(uint8(i*40)))
	}
	first.AddTyped("", "recipe.txt", "text/plain", []byte("bread and jam\n"))
	first.AddDoc("Budget", "https://docs.google.com/document/d/budget/edit")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(http.ResponseWriter, *http.Request) {})
	mux.Handle("/", google)
	log.Fatal(http.ListenAndServe("127.0.0.1:18081", mux))
}

// picture draws something that is easy to tell apart.
func picture(shade uint8) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 220, 150))
	for x := range 220 {
		for y := range 150 {
			img.Set(x, y, color.RGBA{shade, uint8(y), 255 - uint8(x), 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}
