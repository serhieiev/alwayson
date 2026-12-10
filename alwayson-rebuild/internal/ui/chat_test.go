package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"alwayson-rebuild/internal/gemini"
	"alwayson-rebuild/internal/usage"
	"google.golang.org/genai"
)

func TestChatRateLimitDetails(t *testing.T) {
	api := genai.APIError{Code: 429, Details: []map[string]any{
		{"@type": "type.googleapis.com/google.rpc.QuotaFailure", "violations": []any{map[string]any{"quotaId": "RequestsPerDay"}}},
		{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "42s"},
	}}
	msg := modelError(api)
	if !strings.Contains(msg, "RequestsPerDay") || !strings.Contains(msg, "42s") {
		t.Fatal(msg)
	}
	if msg := modelError(genai.APIError{Code: 429}); strings.Contains(msg, "Retry after") {
		t.Fatalf("unexpected retry time without provider guidance: %s", msg)
	}
}

// The hosted chat model emits a signed function call and an empty stream trailer.
// Only the signed call belongs in the next GenerateContent request.
func TestChatReplaysCallWithoutEmptyTrailer(t *testing.T) {
	turns := 0
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Contents []*genai.Content }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(part string) {
			fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[%s]}}]}\n\n", part)
		}
		turns++
		if turns == 1 {
			send(`{"functionCall":{"id":"a","name":"get_services","args":{"service":"lab-checkout"}},"thoughtSignature":"YWJj"}`)
			send("{}")
			return
		}
		if len(req.Contents) != 3 || len(req.Contents[1].Parts) != 1 || string(req.Contents[1].Parts[0].ThoughtSignature) != "abc" || req.Contents[2].Parts[0].FunctionResponse.ID != "a" {
			t.Error("incorrect replay")
		}
		send(`{"text":"lab-platform, tier 2."}`)
	}))
	defer endpoint.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", endpoint.URL)
	t.Setenv("GEMINI_API_KEY", "local-test")
	c, err := gemini.New(t.Context(), gemini.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Client: c, ChatModel: "test", Timeout: 5 * time.Second, Query: func(_ context.Context, name string, args map[string]any) (any, error) {
		if name != "get_services" || args["service"] != "lab-checkout" {
			t.Fatal("wrong query")
		}
		return map[string]any{"team": "lab-platform", "tier": 2}, nil
	}}
	w := httptest.NewRecorder()
	o.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/api/chat", strings.NewReader(`{"messages":[{"role":"user","text":"Who owns lab-checkout?"}]}`)))
	stream := w.Body.String()
	if turns != 2 || !strings.Contains(stream, "event: tool") || !strings.Contains(stream, "lab-platform, tier 2.") || !strings.Contains(stream, "event: done") {
		t.Fatalf("incomplete chat %s", stream)
	}
}

func TestChatCapPreventsSecondProviderRequest(t *testing.T) {
	calls := 0
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ready\"}]}}],\"usageMetadata\":{\"totalTokenCount\":8}}\n\n")
	}))
	defer endpoint.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", endpoint.URL)
	t.Setenv("GEMINI_API_KEY", "local-test")
	c, err := gemini.New(t.Context(), gemini.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	c.Tracker = usage.New("lab", map[string]usage.Limits{"test": {RPD: 1}})
	h := Options{Client: c, ChatModel: "test", Timeout: time.Second * 5}.Handler()
	for _, want := range []string{"event: done", "rpd cap reached, resets at"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/api/chat", strings.NewReader(`{"messages":[{"role":"user","text":"say ready"}]}`)))
		if !strings.Contains(w.Body.String(), want) {
			t.Fatal(w.Body.String())
		}
	}
	row := c.Tracker.Snapshot().Models[0]
	if calls != 1 || row.Day.Requests != 1 || row.Day.Tokens != 8 || row.Day.Blocked != 1 {
		t.Fatalf("%d hosted requests: %+v", calls, row)
	}
}
