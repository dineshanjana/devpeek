package har

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

func TestBuild(t *testing.T) {
	start := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	reqs := []model.Request{
		{ID: 1, TabID: "T1", State: model.StateFinished, StartedAt: start, Method: "PATCH",
			URL: "http://localhost:8080/api/profile?a=1&b=x%20y", Protocol: "http/1.1", ResourceType: "fetch",
			RequestHeaders: model.Headers{"Content-Type": "application/json", "Cookie": "sid=1; theme=dark"},
			RequestBody:    model.Body{State: model.BodyCaptured, Text: `{"dob":"x"}`},
			Status:         500, StatusText: "Internal Server Error", MIMEType: "application/json",
			ResponseHeaders: model.Headers{"Set-Cookie": "a=1; Path=/\nb=2; HttpOnly"},
			ResponseBody:    model.Body{State: model.BodyCaptured, Text: `{"error":"bad"}`},
			DurationMs:      230, RemoteAddress: "[::1]:8080",
			Timing: &model.Timing{DNSMs: -1, ConnectMs: -1, SSLMs: -1, SendMs: 0.2, WaitMs: 200, ReceiveMs: 5},
		},
		{ID: 2, TabID: "T1", State: model.StateFinished, StartedAt: start, Method: "GET", URL: "http://localhost:3000/new",
			Redirects: []model.Redirect{{URL: "http://localhost:3000/old", Method: "GET", Status: 302, Location: "/new"}},
			Status:    200, ResponseBody: model.Body{State: model.BodyEvicted}},
		{ID: 3, State: model.StatePending, URL: "http://x/"},
	}
	l := Build(reqs, "1.0.0", func(string) string { return "Profile" }, "")
	if len(l.Log.Entries) != 3 || len(l.Log.Pages) != 1 || l.Log.Pages[0].Title != "Profile" {
		t.Fatalf("entries=%d pages=%+v", len(l.Log.Entries), l.Log.Pages)
	}
	e := l.Log.Entries[0]
	if e.Request.PostData == nil || e.Request.PostData.Text != `{"dob":"x"}` || len(e.Request.Cookies) != 2 ||
		len(e.Request.QueryString) != 2 || e.Request.QueryString[1].Value != "x y" {
		t.Errorf("request = %+v", e.Request)
	}
	if e.Response.Status != 500 || e.Response.Content.Text != `{"error":"bad"}` || len(e.Response.Cookies) != 2 || len(e.Response.Headers) != 2 {
		t.Errorf("response = %+v", e.Response)
	}
	if e.ServerIPAddress != "::1" || e.Timings.Wait != 200 || e.Timings.DNS != -1 || e.Timings.Blocked != 24.8 {
		t.Errorf("timings/ip = %+v %q", e.Timings, e.ServerIPAddress)
	}
	if hop := l.Log.Entries[1]; hop.Response.Status != 302 || hop.Response.RedirectURL != "/new" || hop.Request.URL != "http://localhost:3000/old" {
		t.Errorf("redirect hop = %+v", hop)
	}
	if c := l.Log.Entries[2].Response.Content.Comment; c != "body not captured: evicted_by_browser" {
		t.Errorf("comment = %q", c)
	}
	if _, err := json.Marshal(l); err != nil {
		t.Fatal(err)
	}
}
