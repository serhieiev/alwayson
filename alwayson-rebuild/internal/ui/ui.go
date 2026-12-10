// Package ui serves the controller's embedded browser client and model proxies.
package ui

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"time"

	"alwayson-rebuild/internal/gemini"
	"google.golang.org/genai"
)

//go:embed static
var assets embed.FS

type Options struct {
	LabTools                                         []*genai.FunctionDeclaration
	GraphServices                                    func(context.Context, string) (any, error)
	Query                                            func(context.Context, string, map[string]any) (any, error)
	Workspace, Reader, ChatModel, VoiceModel, Prompt string
	Timeout                                          time.Duration
	Client                                           *gemini.Client
}

func (o Options) Handler() http.Handler {
	mux := http.NewServeMux()
	dir, _ := fs.Sub(assets, "static")
	mux.Handle("GET /", http.FileServerFS(dir))
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"workspace": o.Workspace, "reader": o.Reader, "gemini": o.Client != nil, "chat_model": o.ChatModel, "voice_model": o.VoiceModel})
	})
	for _, kind := range []string{"services", "events", "issues", "health", "usage"} {
		mux.HandleFunc("GET /api/"+kind, func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			q := r.URL.Query()
			var page any
			var err error
			if kind == "services" {
				page, err = o.GraphServices(ctx, q.Get("service"))
			} else {
				args := map[string]any{"service": q.Get("service"), "reason": q.Get("reason"), "status": q.Get("status")}
				if kind == "issues" {
					args["issue_id"] = q.Get("issue_id")
				}
				page, err = o.Query(ctx, "get_"+kind, args)
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			writeJSON(w, page)
		})
	}
	mux.HandleFunc("POST /api/chat", o.chat)
	mux.HandleFunc("GET /api/voice", o.voice)
	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		protected.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (o Options) readTools() []*genai.Tool {
	text := &genai.Schema{Type: genai.TypeString}
	decl := func(name, desc string, props map[string]*genai.Schema) *genai.FunctionDeclaration {
		return &genai.FunctionDeclaration{Name: name, Description: desc, Parameters: &genai.Schema{Type: genai.TypeObject, Properties: props}}
	}
	decls := []*genai.FunctionDeclaration{
		gemini.DependencyTool(),
		decl("get_services", "Look up service ownership, exact service name, tier, direct dependencies, dependent count and blast radius.", map[string]*genai.Schema{"service": text}),
		decl("get_events", "Read current Kubernetes Events. Filter by exact service and reason.", map[string]*genai.Schema{"service": text, "reason": text}),
		decl("get_issues", "Inspect issues in this process. Status defaults to open.", map[string]*genai.Schema{"service": text, "status": text}),
		{Name: "get_usage", Description: "Read current model usage, configured caps and reset times."},
		{Name: "get_health", Description: "Read the latest stored reflection summary and its timestamp for this workspace."},
	}
	return []*genai.Tool{{FunctionDeclarations: append(decls, o.LabTools...)}}
}

func (o Options) call(ctx context.Context, f *genai.FunctionCall) *genai.FunctionResponse {
	response := map[string]any{}
	known := false
	for _, d := range o.readTools()[0].FunctionDeclarations {
		if d.Name == f.Name {
			known = true
			break
		}
	}
	if known {
		result, err := o.Query(ctx, f.Name, f.Args)
		if err != nil {
			response["error"] = err.Error()
		} else {
			response["result"] = result
		}
	} else {
		response["error"] = fmt.Sprintf("Unknown read-only tool %q", f.Name)
	}
	return &genai.FunctionResponse{ID: f.ID, Name: f.Name, Response: response}
}
