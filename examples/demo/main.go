// Command demo is a tiny two-server app with a deliberate bug, used to try
// Devpeek end to end and to record the README demo.
//
//	go run ./examples/demo
//	devpeek start --open http://localhost:4173
//
// Click "Save profile": the frontend sends dob as DD-MM-YYYY, the API
// expects YYYY-MM-DD and returns 500. Open http://localhost:4173/?fixed=1
// to send the correct format.
//
// "Load team" shows what `devpeek doctor` finds: the same request sent
// twice, one request per user (N+1) and a slow endpoint. The page also keeps
// a WebSocket open (/api/live) for `devpeek ws`.
//
// "Invite teammate" has a contract bug: the frontend sends team_id as a
// string ("7", from a <select>) and sendEmail in camelCase, while the Go
// struct wants an int team_id and send_email. Try: devpeek contract --go .
//
// "Export" crashes the API with a panic. The API uses the Devpeek Go
// middleware, so `devpeek inspect` shows the handler that served each
// request, its (fake) database queries, its log lines and the panic stack.
// Run it under `devpeek run -- go run ./examples/demo` to see its output in
// `devpeek logs` as well.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"flag"
	"log"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/coder/websocket"

	devpeek "github.com/dineshanjana/devpeek/middleware"
)

//go:embed static/index.html
var indexHTML []byte

//go:embed static/app.js
var appJS []byte

var isoDate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func main() {
	webAddr := flag.String("web", "127.0.0.1:4173", "frontend address")
	apiAddr := flag.String("api", "127.0.0.1:8089", "API address")
	flag.Parse()
	// Log lines also go to Devpeek, tagged with the request they belong to.
	slog.SetDefault(slog.New(devpeek.SlogHandler(slog.NewTextHandler(os.Stderr, nil), devpeek.WithService("demo-api"))))

	web := http.NewServeMux()
	web.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	web.HandleFunc("/app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Write(appJS)
	})

	api := http.NewServeMux()
	api.HandleFunc("GET /api/users", func(w http.ResponseWriter, r *http.Request) {
		query(r.Context(), "SELECT id, name FROM users ORDER BY id LIMIT 50", 4*time.Millisecond)
		users := []map[string]any{}
		for i, n := range []string{"Sam", "Alex", "Riya", "Jon", "Mei", "Omar", "Lena", "Kai"} {
			users = append(users, map[string]any{"id": 12 + i, "name": n})
		}
		writeJSON(w, 200, users)
	})
	api.HandleFunc("GET /api/stats", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1300 * time.Millisecond) // slow on purpose: doctor flags it
		writeJSON(w, 200, map[string]any{"active": 8, "saved_today": 3})
	})
	api.HandleFunc("GET /api/live", live)
	api.HandleFunc("GET /api/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		query(r.Context(), "SELECT id, name, email FROM users WHERE id = $1", 2*time.Millisecond)
		writeJSON(w, 200, map[string]any{"id": r.PathValue("id"), "name": "Sam", "email": "sam@example.test"})
	})
	api.HandleFunc("PATCH /api/profile", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			writeJSON(w, 401, map[string]string{"error": "missing token"})
			return
		}
		var body struct {
			DisplayName string `json:"display_name"`
			DOB         string `json:"dob"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid JSON"})
			return
		}
		if !isoDate.MatchString(body.DOB) {
			slog.ErrorContext(r.Context(), "UpdateProfile: invalid date format", "dob", body.DOB, "expected", "YYYY-MM-DD")
			writeJSON(w, 500, map[string]string{"error": "invalid date format, expected YYYY-MM-DD"})
			return
		}
		query(r.Context(), "UPDATE profiles SET display_name = $1, dob = $2 WHERE user_id = $3", 6*time.Millisecond)
		slog.InfoContext(r.Context(), "profile saved", "user", 12)
		writeJSON(w, 200, map[string]any{"ok": true, "dob": body.DOB, "display_name": body.DisplayName})
	})
	api.HandleFunc("POST /api/invites", createInvite)
	api.HandleFunc("GET /api/export", func(w http.ResponseWriter, r *http.Request) {
		rows := loadExportRows(r.Context())
		writeJSON(w, 200, map[string]any{"first": rows[0]}) // BUG: no rows → index out of range
	})
	api.HandleFunc("GET /api/no-cors", func(w http.ResponseWriter, r *http.Request) {
		writeJSONNoCORS(w, 200, map[string]string{"secret": "this response is blocked by CORS"})
	})

	go func() {
		log.Printf("API      http://%s", *apiAddr)
		log.Fatal(http.ListenAndServe(*apiAddr, cors(devpeek.Handler(api, devpeek.WithService("demo-api")))))
	}()
	log.Printf("frontend http://%s  (bug)   ·   http://%s/?fixed=1  (fixed)", *webAddr, *webAddr)
	log.Fatal(http.ListenAndServe(*webAddr, web))
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/no-cors" {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, PATCH, POST, OPTIONS")
		}
		if r.URL.Path == "/api/live" {
			next.ServeHTTP(w, r) // WebSocket: no CORS headers
			return
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// InviteRequest is the body of POST /api/invites.
type InviteRequest struct {
	Email     string `json:"email"`
	Role      string `json:"role"`
	TeamID    int    `json:"team_id"`
	SendEmail bool   `json:"send_email"`
}

func createInvite(w http.ResponseWriter, r *http.Request) {
	var req InviteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		slog.WarnContext(r.Context(), "invite: bad request body", "err", err.Error())
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	query(r.Context(), "INSERT INTO invites (email, role, team_id) VALUES ($1, $2, $3)", 3*time.Millisecond)
	writeJSON(w, 201, map[string]any{"id": 501, "email": req.Email, "team_id": req.TeamID, "email_sent": req.SendEmail})
}

// query stands in for a database call, reported to Devpeek as a db span.
func query(ctx context.Context, sql string, d time.Duration) {
	sp := devpeek.StartSpan(ctx, "db", "postgres")
	sp.SetQuery(sql)
	time.Sleep(d)
	sp.End(nil)
}

func loadExportRows(ctx context.Context) []string {
	query(ctx, "SELECT * FROM exports WHERE user_id = $1", 3*time.Millisecond)
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeJSONNoCORS(w http.ResponseWriter, code int, v any) { writeJSON(w, code, v) }

// live is a small WebSocket: it greets, echoes client messages with a
// server timestamp and pushes a few notifications.
func live(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"localhost:*", "127.0.0.1:*"}})
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	send := func(v any) error {
		b, _ := json.Marshal(v)
		return c.Write(ctx, websocket.MessageText, b)
	}
	if send(map[string]any{"type": "hello", "server_time": time.Now().UTC()}) != nil {
		return
	}
	go func() {
		for i := 1; i <= 3; i++ {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			if send(map[string]any{"type": "notification", "n": i, "text": "teammate updated their profile"}) != nil {
				return
			}
		}
	}()
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		var msg map[string]any
		_ = json.Unmarshal(data, &msg)
		if send(map[string]any{"type": "ack", "for": msg["type"], "server_time": time.Now().UTC()}) != nil {
			return
		}
	}
}
