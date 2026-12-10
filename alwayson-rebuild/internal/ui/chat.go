package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"alwayson-rebuild/internal/usage"

	"google.golang.org/genai"
)

type message struct {
	Role string `json:"role"`
	Text string `json:"text"`
}
type event struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	Name string `json:"name,omitempty"`
	Role string `json:"role,omitempty"`
}

func modelError(err error) string {
	var capErr *usage.CapError
	if errors.As(err, &capErr) {
		return capErr.Error()
	}
	var api genai.APIError
	if errors.As(err, &api) {
		if api.Code == http.StatusTooManyRequests {
			msg := "Gemini returned HTTP 429. The chat model reached a rate or quota limit."
			for _, detail := range api.Details {
				switch detail["@type"] {
				case "type.googleapis.com/google.rpc.QuotaFailure":
					violations, _ := detail["violations"].([]any)
					for _, item := range violations {
						v, _ := item.(map[string]any)
						if id, _ := v["quotaId"].(string); id != "" {
							msg += " Limit: " + id + "."
						}
					}
				case "type.googleapis.com/google.rpc.RetryInfo":
					delay, _ := detail["retryDelay"].(string)
					if d, err := time.ParseDuration(delay); err == nil && d > 0 {
						msg += " Retry after " + d.String() + "."
					}
				}
			}
			return msg
		}
		return fmt.Sprintf("Gemini returned HTTP %d. Check model access or try again.", api.Code)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "The model request timed out."
	}
	return "The Gemini connection ended before a response was complete."
}

func (o Options) chat(w http.ResponseWriter, r *http.Request) {
	if o.Client == nil {
		http.Error(w, "Start the controller with --gemini to use chat.", 503)
		return
	}
	var input struct {
		Messages []message `json:"messages"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&input); err != nil || len(input.Messages) == 0 || len(input.Messages) > 20 || input.Messages[len(input.Messages)-1].Role != "user" {
		http.Error(w, "Send 1–20 messages ending with a user question.", 400)
		return
	}
	var history []*genai.Content
	for _, m := range input.Messages {
		if (m.Role != "user" && m.Role != "model") || strings.TrimSpace(m.Text) == "" {
			http.Error(w, "Invalid chat message.", 400)
			return
		}
		history = append(history, &genai.Content{Role: m.Role, Parts: []*genai.Part{{Text: m.Text}}})
	}
	ctx, cancel := context.WithTimeout(r.Context(), o.Timeout)
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(e event) error {
		b, _ := json.Marshal(e)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, b); err != nil {
			return err
		}
		return http.NewResponseController(w).Flush()
	}
	cfg := &genai.GenerateContentConfig{SystemInstruction: &genai.Content{Parts: []*genai.Part{{Text: o.Prompt}}}, Tools: o.readTools()}
	calls := 0
	for turn := 0; turn < 8; turn++ {
		answer := &genai.Content{Role: "model"}
		var results []*genai.Part
		hasText := false
		for chunk, err := range o.Client.StreamChat(ctx, o.ChatModel, history, cfg) {
			if err != nil {
				_ = emit(event{Type: "error", Text: modelError(err)})
				return
			}
			if len(chunk.Candidates) == 0 || chunk.Candidates[0].Content == nil {
				continue
			}
			for _, p := range chunk.Candidates[0].Content.Parts {
				// A stream can end with an empty part. Gemini rejects it in replayed history.
				if p == nil || (p.Text == "" && p.FunctionCall == nil && len(p.ThoughtSignature) == 0) {
					continue
				}
				answer.Parts = append(answer.Parts, p)
				if p.FunctionCall != nil {
					calls++
					if calls > 16 {
						_ = emit(event{Type: "error", Text: "Chat reached its tool limit."})
						return
					}
					if emit(event{Type: "tool", Name: p.FunctionCall.Name}) != nil {
						return
					}
					results = append(results, &genai.Part{FunctionResponse: o.call(ctx, p.FunctionCall)})
				} else if !p.Thought && p.Text != "" {
					hasText = true
					if emit(event{Type: "text", Text: p.Text}) != nil {
						return
					}
				}
			}
		}
		if len(results) == 0 {
			if !hasText {
				_ = emit(event{Type: "error", Text: "Gemini returned an empty answer."})
				return
			}
			_ = emit(event{Type: "done"})
			return
		}
		history = append(history, answer, &genai.Content{Role: "user", Parts: results})
	}
	_ = emit(event{Type: "error", Text: "Chat reached its turn limit."})
}
