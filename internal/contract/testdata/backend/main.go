package main

import (
	"encoding/json"
	"net/http"
	"time"

	"example.com/backend/handlers"
	"github.com/gin-gonic/gin"
	"github.com/go-chi/chi/v5"
	"github.com/gorilla/mux"
)

func main() {
	m := http.NewServeMux()
	m.HandleFunc("PATCH /api/profile", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			DisplayName string `json:"display_name"`
			DOB         string `json:"dob"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
	})
	h := &handlers.Handler{}
	m.HandleFunc("POST /api/invites", h.CreateInvite)
	m.HandleFunc("POST /api/events", createEvent)

	r := gin.New()
	api := r.Group("/v2")
	api.POST("/orders", h.CreateOrder)

	c := chi.NewRouter()
	c.Route("/v3", func(r chi.Router) {
		r.Post("/notes/{id}", saveNote)
	})

	g := mux.NewRouter()
	g.HandleFunc("/v4/tags", handlers.SaveTags).Methods("PUT")
}

type Event struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

func createEvent(w http.ResponseWriter, r *http.Request) {
	var ev Event
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ev); err != nil {
		return
	}
}

func saveNote(w http.ResponseWriter, r *http.Request) { decodeNote(w, r) }

func decodeNote(w http.ResponseWriter, r *http.Request) {
	n := &Note{}
	_ = json.NewDecoder(r.Body).Decode(n)
}

type Note struct {
	Text   string `json:"text"`
	Pinned *bool  `json:"pinned"`
}
