package gemini

import "google.golang.org/genai"

// DependencyTool gives chat, voice and reflection the same direction convention.
func DependencyTool() *genai.FunctionDeclaration {
	return &genai.FunctionDeclaration{
		Name:        "get_dependencies",
		Description: "Read recorded service relationships in X-Ray. Up means what the service depends on; down means what depends on it. For questions asking both, use direction both in one call. If the exact name is unknown, retry with a unique suggested qualified name, or ask which match the user means. Answer dependency-only questions from the successful result, including empty lists (no recorded edges).",
		Parameters: &genai.Schema{Type: genai.TypeObject, Required: []string{"service"}, Properties: map[string]*genai.Schema{
			"service":   {Type: genai.TypeString, Description: "Exact service name or catalog-qualified name"},
			"direction": {Type: genai.TypeString, Enum: []string{"up", "down", "both"}, Description: "Defaults to both"},
			"depth":     {Type: genai.TypeInteger, Description: "Maximum distance, from 1 to 3 hops. Defaults to 1."},
		}},
	}
}
