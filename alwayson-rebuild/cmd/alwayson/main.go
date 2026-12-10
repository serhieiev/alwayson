package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"alwayson-rebuild/internal/analyzer"
	"alwayson-rebuild/internal/controller"
	"alwayson-rebuild/internal/gemini"
	"alwayson-rebuild/internal/mcp"
	"alwayson-rebuild/internal/reflection"
	"alwayson-rebuild/internal/ui"
	"alwayson-rebuild/internal/usage"
	"alwayson-rebuild/internal/xray"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"google.golang.org/genai"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

type agentOptions struct {
	checkGemini                        bool
	usage                              *usage.Tracker
	reflect, seedOnly                  bool
	web                                bool
	chatModel, chatSeed                string
	chatTimeout                        time.Duration
	models                             *gemini.Client
	voiceModel                         string
	review                             reflection.Config
	promptKey, promptSeed              string
	promptTTL                          time.Duration
	kubeconfig, kubeContext, namespace string
	resync                             time.Duration
	listen, checkServer                string
	queryTool, queryArgs               string
	xrayServer, xrayMap, xrayLookup    string
	servers, headers                   []string
	events                             controller.LogOptions
	analyze, decisions                 bool
	warnThreshold, criticalThreshold   float64
	decisionTimeout                    time.Duration
}

func main() {
	var opts agentOptions
	flag.StringVar(&opts.kubeconfig, "kubeconfig", "", "Path to the reader kubeconfig (required for the informer)")
	flag.StringVar(&opts.kubeContext, "context", "alwayson-reader", "Named kubeconfig context")
	flag.StringVar(&opts.namespace, "namespace", "alwayson-lab", "Namespace to watch")
	flag.DurationVar(&opts.resync, "resync", 0, "Local cache resync interval (0 disables periodic resync)")
	flag.StringVar(&opts.listen, "mcp-listen", "", "Serve MCP at /mcp on this address (e.g. 127.0.0.1:8090)")
	flag.StringVar(&opts.checkServer, "mcp-check", "", "Discover tools, call get_version on this named upstream, and exit")
	flag.StringVar(&opts.queryTool, "mcp-call", "", "With --mcp-check, call get_issues, get_events, get_services, get_dependencies, get_usage, get_health or a registered k8s_/github_ lab read and print structured JSON")
	flag.StringVar(&opts.queryArgs, "mcp-args", "{}", "JSON arguments for --mcp-call")
	flag.StringVar(&opts.xrayServer, "xray-server", "xray", "MCP upstream name for the X-Ray catalog")
	flag.StringVar(&opts.xrayMap, "xray-map", "lab-services", "X-Ray map to search for services")
	flag.StringVar(&opts.xrayLookup, "xray-lookup", "", "Look up this exact catalog service via MCP, print its node and exit")
	flag.BoolVar(&opts.analyze, "analyze", false, "Analyze new Warning deliveries using the named X-Ray upstream")
	flag.Float64Var(&opts.warnThreshold, "threshold-warning", 0.2, "Minimum catalog blast radius to open a warning issue")
	flag.Float64Var(&opts.criticalThreshold, "threshold-critical", 0.5, "Minimum catalog blast radius to open a critical issue")
	flag.BoolVar(&opts.decisions, "decisions-severity", true, "Ask Gemini about new issues when --gemini is enabled")
	flag.DurationVar(&opts.decisionTimeout, "decision-timeout", 20*time.Second, "Maximum time to wait for an issue decision")
	flag.Func("mcp-server", "Named upstream (repeatable): name=url or name=cmd:program args", func(v string) error {
		opts.servers = append(opts.servers, v)
		return nil
	})
	flag.Func("mcp-header", "HTTP upstream header (repeatable): name:Key=Value", func(v string) error {
		opts.headers = append(opts.headers, v)
		return nil
	})
	logLevel := flag.String("log-level", "info", "Minimum zerolog level")
	logFormat := flag.String("log-format", "json", "Log format (json or console)")
	enableGemini := flag.Bool("gemini", false, "Initialize the Gemini client alongside the informer")
	flag.BoolVar(&opts.checkGemini, "gemini-check", false, "Summarize a fixed sample with the fast model and exit")
	models := gemini.Defaults()
	flag.StringVar(&models.Auth, "gemini-auth", models.Auth, "auto (key first), apikey or adc")
	flag.StringVar(&models.Project, "gemini-project", "", "Vertex AI project (defaults to GOOGLE_CLOUD_PROJECT)")
	flag.StringVar(&models.Location, "gemini-location", models.Location, "Vertex AI location")
	flag.StringVar(&models.DecisionModel, "gemini-decision-model", models.DecisionModel, "Decisions API model")
	flag.StringVar(&models.FastModel, "gemini-fast-model", models.FastModel, "Summary and classification model")
	flag.StringVar(&models.LiveModel, "gemini-live-model", models.LiveModel, "Live session model")
	flag.BoolVar(&opts.reflect, "reflection", false, "Run scheduled and change-aware workspace reflection with --gemini --analyze")
	flag.BoolVar(&opts.seedOnly, "reflection-seed-only", false, "Verify or seed the X-Ray prompt and exit")
	flag.StringVar(&opts.promptKey, "reflection-prompt-key", "reflection-system-prompt", "Name of the prompt note in X-Ray session memory")
	flag.StringVar(&opts.promptSeed, "reflection-prompt-seed", "", "Read this prompt file only if the X-Ray note is missing")
	flag.DurationVar(&opts.promptTTL, "reflection-prompt-ttl", 5*time.Minute, "Reuse the verified X-Ray prompt for this duration")
	flag.StringVar(&opts.review.Model, "reflection-model", "gemini-3.8-flash", "Gemini model used for reflection")
	flag.DurationVar(&opts.review.IssueDebounce, "reflection-issue-debounce", 45*time.Second, "Coalesce changes to issue status or severity")
	flag.BoolVar(&opts.review.CriticalBypass, "reflection-critical-bypass", true, "Let new or escalated warning and critical issues bypass the early-pass gap")
	flag.DurationVar(&opts.review.Check, "reflection-check-interval", 10*time.Minute, "Interval between reflection checks")
	flag.DurationVar(&opts.review.Interval, "reflection-interval", 3*time.Hour, "Scheduled review interval")
	flag.DurationVar(&opts.review.MinGap, "reflection-min-early-gap", 30*time.Minute, "Minimum interval before a change triggers another pass")
	flag.DurationVar(&opts.review.Stale, "reflection-stale-after", 6*time.Hour, "Review idle workspace summaries after this age")
	flag.DurationVar(&opts.review.Timeout, "reflection-timeout", 5*time.Minute, "Whole reflection pass timeout")
	flag.DurationVar(&opts.review.CallTimeout, "reflection-call-timeout", 2*time.Minute, "One reflection model request timeout")
	flag.BoolVar(&opts.web, "ui", true, "Serve the embedded workspace UI on --mcp-listen")
	flag.StringVar(&opts.chatModel, "chat-model", "gemini-3-flash-preview", "Text chat model")
	flag.DurationVar(&opts.chatTimeout, "chat-timeout", 2*time.Minute, "Whole chat request timeout")
	flag.StringVar(&opts.chatSeed, "chat-prompt-seed", "", "Seed the global chat prompt if missing")
	flag.StringVar(&opts.voiceModel, "voice-model", "", "Override --gemini-live-model for UI voice")
	events := &opts.events
	flag.BoolVar(&events.SkipInfo, "skip-info", true, "Skip info-level Normal Event adds")
	flag.BoolVar(&events.Dedup, "dedup", true, "Summarize repeated Event notifications")
	flag.DurationVar(&events.Window, "dedup-window", 5*time.Minute, "Window starting at the first observation")
	flag.IntVar(&events.MaxKeys, "dedup-max-keys", 10000, "Maximum number of active Event groups")
	var limitSpecs []string
	flag.Func("model-limit", "Repeatable model=rpm:N,tpm:N,rpd:N,vpd:N,cpd:N (0 is unlimited)", func(v string) error { limitSpecs = append(limitSpecs, v); return nil })
	flag.Parse()

	level, err := zerolog.ParseLevel(*logLevel)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var output io.Writer = os.Stderr
	switch *logFormat {
	case "json":
	case "console":
		output = zerolog.ConsoleWriter{Out: os.Stderr}
	default:
		fmt.Fprintln(os.Stderr, "--log-format must be json or console")
		os.Exit(2)
	}
	log := zerolog.New(output).Level(level).With().Timestamp().
		Str("context", opts.kubeContext).Str("namespace", opts.namespace).Logger()
	if opts.voiceModel != "" {
		models.LiveModel = opts.voiceModel
	}
	opts.voiceModel = models.LiveModel
	limits, err := usage.Parse(limitSpecs, []string{models.DecisionModel, models.FastModel, opts.chatModel, opts.voiceModel, opts.review.Model})
	if err != nil {
		log.Fatal().Err(err).Msg("invalid --model-limit")
	}
	opts.usage = usage.New(opts.namespace, limits)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var generate reflection.Generate
	var decide analyzer.DecideFunc
	if *enableGemini || opts.checkGemini {
		modelClient, err := gemini.New(ctx, models)
		if err != nil {
			log.Fatal().Err(err).Msg("initialize Gemini")
		}
		modelClient.Tracker = opts.usage
		opts.models = modelClient
		generate = modelClient.GenerateContent
		if opts.decisions {
			decide = modelClient.DecideWithConfidence
		}
		log.Info().Str("auth", modelClient.Auth()).Str("decision_model", models.DecisionModel).
			Str("fast_model", models.FastModel).Str("live_model", models.LiveModel).Msg("Gemini client configured")

	}
	if err := runAgent(ctx, opts, decide, generate, models.DecisionModel, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal().Err(err).Msg("agent failed")
	}
}

func runAgent(ctx context.Context, opts agentOptions, decide analyzer.DecideFunc, generate reflection.Generate, decisionModel string, log zerolog.Logger) error {
	specs, err := mcp.ParseUpstreams(opts.servers, opts.headers)
	if err != nil {
		return err
	}
	if opts.queryTool != "" && opts.checkServer == "" {
		return errors.New("--mcp-call requires --mcp-check=<upstream name>")
	}
	if opts.checkServer != "" && opts.xrayLookup != "" {
		return errors.New("choose one of --mcp-check and --xray-lookup")
	}
	if opts.checkServer != "" || opts.xrayLookup != "" {
		sessions := mcp.Connect(ctx, specs, log)
		defer sessions.Close()
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if opts.xrayLookup != "" {
			if sessions[opts.xrayServer] == nil {
				return fmt.Errorf("X-Ray upstream %q is not connected; check --mcp-server and the port-forward", opts.xrayServer)
			}
			service, err := xray.LookupService(callCtx, sessions, opts.xrayServer, opts.xrayMap, opts.xrayLookup)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(service)
		}
		if opts.queryTool != "" {
			switch opts.queryTool {
			case "get_issues", "get_events", "get_services", "get_dependencies", "get_usage", "get_health":
			default:
				if !mcp.IsLabRead(opts.queryTool) {
					return fmt.Errorf("unknown query tool %q", opts.queryTool)
				}
			}
			var args map[string]any
			if err := json.Unmarshal([]byte(opts.queryArgs), &args); err != nil || args == nil {
				return errors.New("--mcp-args must be a JSON object")
			}
			result, err := sessions.CallTool(callCtx, opts.checkServer, opts.queryTool, args)
			if err != nil {
				return err
			}
			if result.IsError {
				return fmt.Errorf("%s: %s", opts.queryTool, queryError(result))
			}
			return json.NewEncoder(os.Stdout).Encode(result.StructuredContent)
		}
		result, err := sessions.CallTool(callCtx, opts.checkServer, "get_version", map[string]any{})
		if err != nil || result.IsError {
			return fmt.Errorf("get_version failed on MCP server %q", opts.checkServer)
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	if opts.reflect && !opts.seedOnly && (!opts.analyze || generate == nil) {
		return errors.New("--reflection requires --analyze and --gemini")
	}
	sessions := mcp.Connect(ctx, specs, log)
	defer sessions.Close()
	if mem := mcp.UsageUpstream(specs, opts.xrayServer, log); mem != nil {
		defer mem.Close()
		stopUsage := opts.usage.Start(ctx, mem, opts.xrayServer, log)
		defer stopUsage()
	}
	if opts.checkGemini {
		summary, err := opts.models.Summarize(ctx, "The lab informer started. Its Event cache synced successfully.")
		if err != nil {
			line := log.Error()
			var apiErr genai.APIError
			if errors.As(err, &apiErr) {
				line.Int("http_status", apiErr.Code)
				for _, detail := range apiErr.Details {
					if detail["@type"] != "type.googleapis.com/google.rpc.ErrorInfo" {
						continue
					}
					if reason, ok := detail["reason"].(string); ok {
						line.Str("reason", reason)
					}
					metadata, _ := detail["metadata"].(map[string]any)
					if service, ok := metadata["service"].(string); ok {
						line.Str("service", service)
					}
					break
				}
			}
			line.Msg("Gemini check failed")
			var capped *usage.CapError
			if errors.As(err, &capped) {
				return capped
			}
			return errors.New("Gemini check failed")
		}
		log.Info().Str("summary", summary).Msg("Gemini check passed")
		return nil
	}
	prompt := reflection.Prompt{Memory: reflection.Memory{Caller: sessions, Server: opts.xrayServer, Workspace: opts.namespace}, Key: opts.promptKey, Seed: opts.promptSeed, TTL: opts.promptTTL}
	if opts.reflect || opts.seedOnly {
		if opts.promptKey == "" || opts.promptTTL < 0 {
			return errors.New("provide a reflection prompt key and nonnegative TTL")
		}
		if sessions[opts.xrayServer] == nil {
			return errors.New("reflection requires the X-Ray upstream")
		}
		loadCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		node, err := prompt.Load(loadCtx)
		cancel()
		if err != nil {
			return fmt.Errorf("load reflection prompt: %w", err)
		}
		log.Info().Str("prompt_qn", node.QN).Msg("reflection prompt loaded from X-Ray")
		if opts.seedOnly {
			return nil
		}
	}
	if opts.kubeconfig == "" || opts.kubeContext == "" || opts.namespace == "" || opts.resync < 0 {
		return errors.New("kubeconfig, context and namespace are required and resync must be nonnegative")
	}
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: opts.kubeconfig},
		&clientcmd.ConfigOverrides{CurrentContext: opts.kubeContext},
	).ClientConfig()
	if err != nil {
		return fmt.Errorf("load reader configuration: %w", err)
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("create Kubernetes client: %w", err)
	}
	watch := controller.NewWatch(client, opts.namespace, opts.resync)
	lab, err := mcp.DiscoverLabReads(ctx, sessions, opts.kubeContext, opts.namespace, log)
	if err != nil {
		return err
	}
	sources := mcp.Sources{Lab: lab, Usage: opts.usage, ListEvents: watch.ListEvents, Server: opts.xrayServer, Map: opts.xrayMap, Workspace: opts.namespace}
	if sessions[opts.xrayServer] != nil {
		sources.XRay = sessions
	}
	var changes *reflection.Changes
	var enqueue func(*eventsv1.Event)
	if opts.analyze {
		if sessions[opts.xrayServer] == nil {
			return fmt.Errorf("analysis requires connected X-Ray upstream %q", opts.xrayServer)
		}
		a, err := analyzer.New(analyzer.Options{Server: opts.xrayServer, Map: opts.xrayMap, Workspace: opts.namespace, Model: decisionModel,
			Warning: opts.warnThreshold, Critical: opts.criticalThreshold, DecisionTimeout: opts.decisionTimeout}, sessions, decide, log)
		if err != nil {
			return err
		}
		var stopAnalyzer func()
		if opts.reflect {
			changes = reflection.NewChanges()
			a.Issues.OnChange = changes.Notify
		}
		sources.ListIssues = a.Issues.List
		enqueue, stopAnalyzer = a.Start(ctx)
		defer stopAnalyzer()
	}
	if opts.listen != "" {
		var web http.Handler
		if opts.web {
			if opts.chatTimeout <= 0 {
				return errors.New("--chat-timeout must be positive")
			}
			instruction := "Use the read-only lab tools for workspace questions. Give concise answers grounded in their results."
			if opts.chatSeed != "" && sources.XRay == nil {
				return errors.New("--chat-prompt-seed requires X-Ray")
			}
			if opts.models != nil && sources.XRay != nil {
				cp := reflection.Prompt{Memory: prompt.Memory, Key: "chat-system-prompt", Seed: opts.chatSeed}
				load, cancel := context.WithTimeout(ctx, 15*time.Second)
				node, err := cp.Load(load)
				cancel()
				if err == nil {
					instruction = node.Content
					log.Info().Str("prompt_qn", node.QN).Msg("chat prompt loaded from X-Ray")
				} else if opts.chatSeed != "" {
					return fmt.Errorf("load chat prompt: %w", err)
				} else {
					log.Warn().Msg("using built-in chat prompt")
				}
			}
			web = ui.Options{LabTools: lab.Declarations(), GraphServices: sources.GraphServices, Query: sources.Review, Workspace: opts.namespace, Reader: opts.kubeContext, Client: opts.models, ChatModel: opts.chatModel, VoiceModel: opts.voiceModel, Timeout: opts.chatTimeout, Prompt: instruction}.Handler()
		}
		server, err := mcp.Listen(ctx, opts.listen, opts.kubeContext, sources, web, log)
		if err != nil {
			return fmt.Errorf("start MCP listener: %w", err)
		}
		defer func() {
			shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := server.Shutdown(shutdown); err != nil {
				server.Close()
			}
		}()
	}
	if opts.reflect {
		loop := reflection.Loop{
			Changes: changes, Config: opts.review, Prompt: &prompt, Generate: generate,
			Query: sources.Review, Issues: sources.ListIssues, Events: sources.ListEvents,
			Log: log.With().Str("component", "reflection").Str("model", opts.review.Model).Logger(),
		}
		stop, err := loop.Start(ctx)
		if err != nil {
			return err
		}
		defer stop()
	}
	if err := watch.Run(ctx, opts.events, log, enqueue); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("Event informer failed: %w", err)
	}
	log.Info().Msg("Event informer stopped")
	return nil
}

func queryError(result *sdk.CallToolResult) string {
	for _, c := range result.Content {
		if text, ok := c.(*sdk.TextContent); ok {
			return text.Text
		}
	}
	return "query failed"
}
