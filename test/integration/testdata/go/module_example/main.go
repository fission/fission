package main

import (
	"log"
	"net/http"

	"example.org/stringutil"
)

// Handler is the entry point for this fission function
func Handler(w http.ResponseWriter, r *http.Request) {
	msg := stringutil.Reverse("tseT elpmaxE rodneV")
	_, err := w.Write([]byte(msg))
	if err != nil {
		log.Printf("Error writing response: %v", err)
	}
}
