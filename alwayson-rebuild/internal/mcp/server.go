package mcp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"runtime"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
)

// Release builds can set these with -ldflags -X.
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildDate = "unknown"
)

type VersionInfo struct {
	Version     string `json:"version"`
	Commit      string `json:"commit"`
	BuildDate   string `json:"buildDate"`
	GoVersion   string `json:"goVersion"`
	KubeContext string `json:"kubeContext,omitempty"`
}

func newServer(kubeContext string, src Sources) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "alwayson-rebuild", Version: Version}, nil)
	sdk.AddTool(s, &sdk.Tool{Name: "get_version", Description: "Read the controller build information and selected Kubernetes context."},
		func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, VersionInfo, error) {
			return nil, VersionInfo{Version: Version, Commit: Commit, BuildDate: BuildDate, GoVersion: runtime.Version(), KubeContext: kubeContext}, nil
		})
	registerQueryTools(s, src)
	src.Lab.register(s)
	return s
}

func Listen(ctx context.Context, address, kubeContext string, src Sources, web http.Handler, log zerolog.Logger) (*http.Server, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	s := newServer(kubeContext, src)
	mux := http.NewServeMux()
	protocol := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	mux.Handle("/mcp", protocol)
	if web != nil {
		mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Vary", "Sec-Fetch-Mode")
			if r.Header.Get("Sec-Fetch-Mode") == "navigate" {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			protocol.ServeHTTP(w, r)
		})
		mux.Handle("/", web)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error().Err(err).Msg("MCP listener stopped")
		}
	}()
	log.Info().Str("listen", listener.Addr().String()).Str("path", "/mcp").Msg("MCP server listening")
	return server, nil
}
