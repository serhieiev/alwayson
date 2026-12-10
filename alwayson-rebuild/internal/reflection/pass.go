package reflection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"alwayson-rebuild/internal/gemini"
	"alwayson-rebuild/internal/usage"

	"google.golang.org/genai"
)

type Generate func(context.Context, string, []*genai.Content, *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error)
type Query func(context.Context, string, map[string]any) (any, error)

type submission struct {
	Summary  string   `json:"health_summary"`
	Memory   []string `json:"memory"`
	Messages []string `json:"messages"`
}

func stringSchema(desc string) *genai.Schema {
	return &genai.Schema{Type: genai.TypeString, Description: desc}
}
func declaration(name, desc string, props map[string]*genai.Schema, required ...string) *genai.FunctionDeclaration {
	return &genai.FunctionDeclaration{Name: name, Description: desc, Parameters: &genai.Schema{Type: genai.TypeObject, Properties: props, Required: required}}
}

func modelTools() []*genai.FunctionDeclaration {
	service := stringSchema("Exact service name. Omit to inspect the workspace.")
	list := &genai.Schema{Type: genai.TypeArray, Items: stringSchema("A concise statement.")}
	return []*genai.FunctionDeclaration{
		declaration("get_issues", "Inspect open issues, including affected objects, severity and Event UID.", map[string]*genai.Schema{"service": service}),
		declaration("get_events", "Inspect current Kubernetes Events for evidence.", map[string]*genai.Schema{"service": service, "reason": stringSchema("Exact Event reason")}),
		gemini.DependencyTool(),
		{Name: "get_usage", Description: "Read model counters, usage caps and reset times."},
		declaration("get_services", "Inspect service catalog ownership, tier and blast radius.", map[string]*genai.Schema{"service": service}),
		declaration("recall_memory", "Read recent durable reflection notes for this workspace.", map[string]*genai.Schema{"query": stringSchema("Topic")}, "query"),
		declaration("submit_reflection", "Finish with a one- or two-sentence health summary, up to three durable observations and up to three optional team message drafts.", map[string]*genai.Schema{"health_summary": stringSchema("Required workspace health summary"), "memory": list, "messages": list}, "health_summary"),
	}
}

func parseSubmission(args map[string]any) (submission, error) {
	var s submission
	b, err := json.Marshal(args)
	if err != nil {
		return s, err
	}
	if err = json.Unmarshal(b, &s); err != nil {
		return s, errors.New("invalid submit_reflection fields")
	}
	words := strings.Fields(s.Summary)
	sentences := 0
	for _, word := range words {
		if sentences == 2 {
			return s, errors.New("use at most two sentences in health_summary")
		}
		if strings.ContainsAny(word[len(word)-1:], ".!?") {
			sentences++
		}
	}
	s.Summary = strings.Join(words, " ")
	if s.Summary == "" || len([]rune(s.Summary)) > 800 {
		return s, errors.New("submit a brief nonempty health_summary")
	}
	if len(s.Memory) > 3 || len(s.Messages) > 3 {
		return s, errors.New("at most three memory items and three message drafts per pass")
	}
	for _, list := range [][]string{s.Memory, s.Messages} {
		for i, v := range list {
			list[i] = strings.TrimSpace(v)
			if list[i] == "" || len([]rune(list[i])) > 1000 {
				return s, errors.New("empty or oversized reflection item")
			}
		}
	}
	return s, nil
}

func (l *Loop) turn(ctx context.Context, history []*genai.Content, cfg *genai.GenerateContentConfig) (*genai.Content, error) {
	for attempt := 0; attempt < 2; attempt++ {
		call, cancel := context.WithTimeout(ctx, l.Config.CallTimeout)
		resp, err := l.Generate(call, l.Config.Model, history, cfg)
		cancel()
		if err == nil {
			if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0] == nil || resp.Candidates[0].Content == nil {
				return nil, errors.New("reflection model returned no candidate")
			}
			return resp.Candidates[0].Content, nil
		}
		var capped *usage.CapError
		if errors.As(err, &capped) {
			return nil, capped
		}
		var api genai.APIError
		if !errors.As(err, &api) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, context.DeadlineExceeded
			}
			return nil, errors.New("reflection model request failed")
		}
		if attempt == 1 || (api.Code != 429 && api.Code != 503 && api.Code != 504) {
			return nil, fmt.Errorf("reflection model returned HTTP %d", api.Code)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil, errors.New("reflection model retry exhausted")
}

func (l *Loop) converse(ctx context.Context, prompt, input string, facts Facts) (submission, error) {
	history := genai.Text(input)
	mode := &genai.FunctionCallingConfig{Mode: genai.FunctionCallingConfigModeAny, AllowedFunctionNames: []string{"get_issues", "get_events", "get_services", "get_dependencies", "get_usage"}}
	cfg := &genai.GenerateContentConfig{SystemInstruction: &genai.Content{Parts: []*genai.Part{{Text: prompt}}}, Tools: []*genai.Tool{{FunctionDeclarations: modelTools()}}, ToolConfig: &genai.ToolConfig{FunctionCallingConfig: mode}}
	read := false
	calls := 0
	challenged := false
	for turn := 0; turn < 8 || (challenged && turn == 8); turn++ {
		content, err := l.turn(ctx, history, cfg)
		if err != nil {
			return submission{}, err
		}
		history = append(history, content) // Preserve the model's complete turn, including thought signatures.
		var replies []*genai.Part
		var functions []*genai.FunctionCall
		for _, p := range content.Parts {
			if p != nil && p.FunctionCall != nil {
				functions = append(functions, p.FunctionCall)
			}
		}
		if len(functions) == 0 {
			return submission{}, errors.New("reflection model returned no tool call")
		}
		for _, f := range functions {
			var result any
			var err error
			switch f.Name {
			case "submit_reflection":
				if !read || len(functions) != 1 {
					err = errors.New("inspect workspace evidence first, then submit in a separate call")
				} else {
					var out submission
					out, err = parseSubmission(f.Args)
					if err == nil && facts.contradicts(out.Summary) {
						if challenged {
							l.Log.Warn().Msg("using factual health summary after failed correction")
							return submission{Summary: facts.summary()}, nil
						}
						challenged = true
						err = fmt.Errorf("summary contradicts the open issue facts. Correct it using: %s", facts.summary())
					}
					if err == nil {
						return out, nil
					}
				}
			case "get_issues", "get_events", "get_services", "get_dependencies", "get_usage":
				calls++
				if calls > 18 {
					return submission{}, errors.New("reflection tool budget exhausted")
				}
				result, err = l.Query(ctx, f.Name, f.Args)
				if err == nil {
					read = true
				}
			case "recall_memory":
				calls++
				if calls > 18 {
					return submission{}, errors.New("reflection tool budget exhausted")
				}
				q, _ := f.Args["query"].(string)
				result, err = l.Prompt.Memory.recall(ctx, q)
			default:
				err = errors.New("unsupported reflection tool")
			}
			response := map[string]any{"result": result}
			if err != nil {
				response = map[string]any{"error": err.Error()}
			}
			reply := genai.NewPartFromFunctionResponse(f.Name, response)
			reply.FunctionResponse.ID = f.ID
			replies = append(replies, reply)
		}
		history = append(history, &genai.Content{Role: "user", Parts: replies})
		if read {
			mode.AllowedFunctionNames = nil
		}
		if challenged || (read && turn >= 5) {
			mode.AllowedFunctionNames = []string{"submit_reflection"}
		}
	}
	return submission{}, errors.New("reflection ended without a valid submit_reflection")
}
