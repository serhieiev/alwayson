// Package gemini owns the model clients used by the lab.
package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"strings"
	"time"

	"alwayson-rebuild/internal/usage"

	"google.golang.org/genai"
	"google.golang.org/genai/interactions/models/decisions"
	"google.golang.org/genai/interactions/models/operations"
)

type Config struct {
	Auth, Project, Location             string
	DecisionModel, FastModel, LiveModel string
}

func Defaults() Config {
	return Config{Auth: "auto", Location: "global", DecisionModel: "gemini-decision-1",
		FastModel: "gemini-3.5-flash-lite", LiveModel: "gemini-3.8-live"}
}

type Client struct {
	Tracker *usage.Tracker
	sdk     *genai.Client
	config  Config
}

// New constructs the SDK client. Model traffic starts only when a caller invokes a model method.
func New(ctx context.Context, cfg Config) (*Client, error) {
	key := strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
	if cfg.Auth == "auto" {
		cfg.Auth = "adc"
		if key != "" {
			cfg.Auth = "apikey"
		}
	}
	var options genai.ClientConfig
	switch cfg.Auth {
	case "apikey":
		if key == "" {
			return nil, errors.New("--gemini-auth=apikey requires GEMINI_API_KEY")
		}
		options.Backend = genai.BackendGeminiAPI
		options.APIKey = key
		options.HTTPOptions.APIVersion = "v1beta"
	case "adc":
		if cfg.Project == "" {
			cfg.Project = os.Getenv("GOOGLE_CLOUD_PROJECT")
		}
		if cfg.Project == "" {
			return nil, errors.New("set --gemini-project or GOOGLE_CLOUD_PROJECT for Vertex AI")
		}
		options.Backend = genai.BackendVertexAI
		options.Project, options.Location = cfg.Project, cfg.Location
		options.HTTPOptions.APIVersion = "v1beta1"
	default:
		return nil, errors.New("--gemini-auth must be auto, apikey or adc")
	}
	sdk, err := genai.NewClient(ctx, &options)
	if err != nil {
		if cfg.Auth == "adc" {
			return nil, errors.New("could not initialize Vertex ADC: check your application-default credentials and Cloud project")
		}
		return nil, errors.New("could not initialize Gemini Developer API client: check API key configuration")
	}
	return &Client{sdk: sdk, config: cfg}, nil
}

func (c *Client) Auth() string { return c.config.Auth }

// Decide returns the selected severity from the Developer API's choice question.
func (c *Client) Decide(ctx context.Context, description string) (string, error) {
	decision, err := c.DecideWithConfidence(ctx, description)
	return decision.Choice, err
}

type Decision struct {
	Choice      string
	Probability float64
}

func (c *Client) DecideWithConfidence(ctx context.Context, description string) (Decision, error) {
	if c.config.Auth != "apikey" {
		return Decision{}, errors.New("the lab Decisions call requires Developer API key authentication")
	}
	choices := map[string]string{
		"info":     "Informational, no material user impact.",
		"warning":  "Degraded service or limited user impact.",
		"critical": "Severe user impact requiring immediate attention.",
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := c.Tracker.Begin(c.config.DecisionModel); err != nil {
		return Decision{}, err
	}
	resp, err := c.sdk.Decisions.Create(ctx, operations.CreateDecisionRequest{Body: decisions.CreateDecisionRequest{
		Model: "models/" + strings.TrimPrefix(c.config.DecisionModel, "models/"),
		Input: decisions.NewInput(description),
		Questions: map[string]decisions.Question{"severity": decisions.NewQuestion(decisions.ChoiceQuestion{
			Criteria: choices, Instructions: decisions.NewChoiceQuestionInstructions("Choose the severity from the described user impact."),
		})},
	}})
	if err != nil {
		return Decision{}, err
	}
	if resp != nil && resp.CreateDecisionResponse != nil {
		if u := resp.CreateDecisionResponse.Usage; u != nil {
			tokens := func(v *int) int64 {
				if v == nil {
					return 0
				}
				return int64(*v)
			}
			c.Tracker.Tokens(c.config.DecisionModel, tokens(u.TotalInputTokens), tokens(u.TotalOutputTokens), tokens(u.TotalTokens))
		}
		answer := resp.CreateDecisionResponse.Answers["severity"].ChoiceAnswer
		if answer != nil {
			if _, ok := choices[answer.Choice]; ok {
				return Decision{Choice: answer.Choice, Probability: answer.Confidence}, nil
			}
		}
	}
	return Decision{}, errors.New("Decisions returned no recognized severity")
}

func (c *Client) generate(ctx context.Context, input string, cfg *genai.GenerateContentConfig) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := c.GenerateContent(ctx, c.config.FastModel, genai.Text(input), cfg)
	if err != nil {
		return "", err
	}
	if resp == nil || strings.TrimSpace(resp.Text()) == "" {
		return "", errors.New("fast model returned no text")
	}
	return strings.TrimSpace(resp.Text()), nil
}

func (c *Client) Summarize(ctx context.Context, text string) (string, error) {
	return c.generate(ctx, text, &genai.GenerateContentConfig{
		SystemInstruction: &genai.Content{Parts: []*genai.Part{{Text: "Summarize the input in one sentence."}}},
	})
}

type Classification struct {
	Label  string `json:"label"`
	Reason string `json:"reason"`
}

func (c *Client) Classify(ctx context.Context, text string) (Classification, error) {
	raw, err := c.generate(ctx, text, &genai.GenerateContentConfig{
		SystemInstruction: &genai.Content{Parts: []*genai.Part{{Text: "Classify the input and explain the label briefly."}}},
		ResponseMIMEType:  "application/json",
		ResponseSchema: &genai.Schema{Type: genai.TypeObject, Required: []string{"label", "reason"},
			Properties: map[string]*genai.Schema{"label": {Type: genai.TypeString}, "reason": {Type: genai.TypeString}}},
	})
	if err != nil {
		return Classification{}, err
	}
	var result Classification
	if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Label == "" || result.Reason == "" {
		return Classification{}, errors.New("fast model returned an invalid classification")
	}
	return result, nil
}

// ConnectLive opens the session on demand. The caller owns the session and closes it.
func (c *Client) ConnectLive(ctx context.Context, cfg *genai.LiveConnectConfig) (*genai.Session, error) {
	if err := c.Tracker.Begin(c.config.LiveModel); err != nil {
		return nil, err
	}
	return c.sdk.Live.Connect(ctx, c.config.LiveModel, cfg)
}

// GenerateContent meters each unary model call; its caller owns the deadline.
func (c *Client) GenerateContent(ctx context.Context, model string, history []*genai.Content, cfg *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
	if err := c.Tracker.Begin(model); err != nil {
		return nil, err
	}
	resp, err := c.sdk.Models.GenerateContent(ctx, model, history, cfg)
	if resp != nil {
		c.recordTokens(model, resp.UsageMetadata)
	}
	return resp, err
}

// StreamChat preserves the model's streamed parts, including function calls and signatures.
func (c *Client) StreamChat(ctx context.Context, model string, history []*genai.Content, cfg *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
	return func(yield func(*genai.GenerateContentResponse, error) bool) {
		if err := c.Tracker.Begin(model); err != nil {
			yield(nil, err)
			return
		}
		var last *genai.GenerateContentResponseUsageMetadata
		defer func() { c.recordTokens(model, last) }()
		for chunk, err := range c.sdk.Models.GenerateContentStream(ctx, model, history, cfg) {
			if chunk != nil && chunk.UsageMetadata != nil {
				last = chunk.UsageMetadata
			}
			if !yield(chunk, err) {
				return
			}
		}
	}
}

func (c *Client) recordTokens(model string, u *genai.GenerateContentResponseUsageMetadata) {
	if u != nil {
		c.Tracker.Tokens(model, int64(u.PromptTokenCount), int64(u.CandidatesTokenCount)+int64(u.ThoughtsTokenCount), int64(u.TotalTokenCount))
	}
}
