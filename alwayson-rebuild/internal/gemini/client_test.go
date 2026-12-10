package gemini

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"google.golang.org/genai"
)

func TestAuthSelection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic-adc.json")
	if err := os.WriteFile(path, []byte(`{"type":"authorized_user","client_id":"test","client_secret":"test","refresh_token":"test","quota_project_id":"lab"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
	t.Setenv("GOOGLE_CLOUD_PROJECT", "lab")
	t.Setenv("GOOGLE_API_KEY", "")
	for _, tt := range []struct{ mode, key, want string }{
		{"auto", "local-test", "apikey"}, {"auto", "", "adc"}, {"adc", "local-test", "adc"},
		{"apikey", "", ""}, {"unknown", "", ""},
	} {
		t.Run(tt.mode+"-"+tt.want, func(t *testing.T) {
			t.Setenv("GEMINI_API_KEY", tt.key)
			cfg := Defaults()
			cfg.Auth = tt.mode
			c, err := New(t.Context(), cfg)
			if tt.want == "" {
				if err == nil {
					t.Fatal("expected configuration error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.Auth() != tt.want {
				t.Fatalf("got auth %s, want %s", c.Auth(), tt.want)
			}
			sdk := c.sdk.ClientConfig()
			if tt.want == "adc" {
				if sdk.Backend != genai.BackendVertexAI || sdk.APIKey != "" || sdk.Credentials == nil || sdk.Project != "lab" {
					t.Fatal("expected Vertex project credentials")
				}
				if _, err := c.Decide(t.Context(), "sample"); err == nil {
					t.Fatal("expected local Decisions rejection on Vertex")
				}
			} else if sdk.Backend != genai.BackendGeminiAPI || sdk.APIKey != tt.key {
				t.Fatal("expected Developer API key")
			}
		})
	}
}

func TestModelRoutes(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "local-test")
	t.Setenv("GOOGLE_API_KEY", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "local-test" {
			t.Error("missing test key")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1beta/decisions":
			var body struct{ Model string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "models/gemini-decision-1" {
				t.Error("wrong Decisions model")
			}
			fmt.Fprint(w, `{"answers":{"severity":{"type":"choice","choice":"warning","confidence":0.8}}}`)
		case "/v1beta/models/gemini-3.5-flash-lite:generateContent":
			var body struct {
				GenerationConfig struct{ ResponseMimeType string }
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			reply := "Cache synced."
			if body.GenerationConfig.ResponseMimeType == "application/json" {
				reply = `{"label":"startup","reason":"cache synced"}`
			}
			fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, reply)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	c, err := New(t.Context(), Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.Decide(t.Context(), "degraded"); err != nil || got != "warning" {
		t.Fatalf("Decide: %q, %v", got, err)
	}
	if got, err := c.Summarize(t.Context(), "startup"); err != nil || got != "Cache synced." {
		t.Fatalf("Summarize: %q, %v", got, err)
	}
	if got, err := c.Classify(t.Context(), "startup"); err != nil || got.Label != "startup" {
		t.Fatalf("Classify: %+v, %v", got, err)
	}
}

func TestLiveSetup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ".BidiGenerateContent") {
			t.Error("wrong Live endpoint")
		}
		var upgrader websocket.Upgrader
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		var request struct{ Setup struct{ Model string } }
		if err := conn.ReadJSON(&request); err != nil || request.Setup.Model != "models/gemini-3.8-live" {
			t.Error("wrong Live setup model")
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"setupComplete":{}}`)); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	t.Setenv("GEMINI_API_KEY", "local-test")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", "ws"+strings.TrimPrefix(server.URL, "http"))
	c, err := New(t.Context(), Defaults())
	if err != nil {
		t.Fatal(err)
	}
	session, err := c.ConnectLive(t.Context(), &genai.LiveConnectConfig{})
	if err != nil {
		t.Fatal(err)
	}
	session.Close()
}
