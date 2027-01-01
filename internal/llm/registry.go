package llm

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

type modelsFile struct {
	DefaultModelID string        `yaml:"default_model_id"`
	Models         []ModelConfig `yaml:"models"`
}

// Registry manages configured ModelConfigs and constructs Providers with fallback support.
type Registry struct {
	defaultID  string
	configs    map[string]ModelConfig
	order      []string
	httpClient *http.Client
}

// LoadRegistry parses a models.yaml file and validates every active model entry.
func LoadRegistry(path string, httpClient *http.Client) (*Registry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read models config %q: %w", path, err)
	}
	return ParseRegistry(data, httpClient)
}

// ParseRegistry parses raw YAML bytes into a validated Registry.
func ParseRegistry(data []byte, httpClient *http.Client) (*Registry, error) {
	var parsed modelsFile
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("parse models yaml: %w", err)
	}
	if len(parsed.Models) == 0 {
		return nil, fmt.Errorf("models config must define at least one model")
	}

	reg := &Registry{
		defaultID:  parsed.DefaultModelID,
		configs:    make(map[string]ModelConfig, len(parsed.Models)),
		order:      make([]string, 0, len(parsed.Models)),
		httpClient: httpClient,
	}

	for _, m := range parsed.Models {
		if strings.TrimSpace(m.ID) == "" {
			return nil, fmt.Errorf("model entry missing id")
		}
		if _, exists := reg.configs[m.ID]; exists {
			return nil, fmt.Errorf("duplicate model id %q", m.ID)
		}
		if m.Status == "" {
			m.Status = "ACTIVE"
		}
		if m.Capabilities.MaxContextWindow <= 0 {
			m.Capabilities.MaxContextWindow = 32768
		}
		if override := strings.TrimSpace(os.Getenv("ANTORC_OLLAMA_BASE_URL")); override != "" &&
			strings.HasPrefix(strings.TrimSpace(m.BaseURL), "http://localhost:11434") {
			suffix := strings.TrimPrefix(strings.TrimSpace(m.BaseURL), "http://localhost:11434")
			m.BaseURL = strings.TrimRight(override, "/")
			if suffix != "" && !strings.HasSuffix(m.BaseURL, suffix) {
				m.BaseURL += suffix
			}
		}
		reg.configs[m.ID] = m
		reg.order = append(reg.order, m.ID)
	}

	if reg.defaultID == "" {
		reg.defaultID = reg.order[0]
	} else if _, ok := reg.configs[reg.defaultID]; !ok {
		return nil, fmt.Errorf("default_model_id %q not found in models list", reg.defaultID)
	}

	for _, id := range reg.order {
		m := reg.configs[id]
		if m.FallbackModelID != "" {
			if m.FallbackModelID == m.ID {
				return nil, fmt.Errorf("model %q cannot reference itself as fallback", m.ID)
			}
			if _, ok := reg.configs[m.FallbackModelID]; !ok {
				return nil, fmt.Errorf("model %q references unknown fallback_model_id %q", m.ID, m.FallbackModelID)
			}
		}
	}

	return reg, nil
}

// DefaultID returns the registry's default model ID.
func (r *Registry) DefaultID() string {
	return r.defaultID
}

// List returns all model configs in declaration order.
func (r *Registry) List() []ModelConfig {
	out := make([]ModelConfig, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.configs[id])
	}
	return out
}

// GetConfig returns the ModelConfig for an ID, or the default when id is empty.
func (r *Registry) GetConfig(id string) (ModelConfig, error) {
	if strings.TrimSpace(id) == "" {
		id = r.defaultID
	}
	cfg, ok := r.configs[id]
	if !ok {
		return ModelConfig{}, fmt.Errorf("unknown model_config_id %q", id)
	}
	return cfg, nil
}

// Get returns a Provider for the requested model ID (or default if empty).
func (r *Registry) Get(id string) (Provider, error) {
	cfg, err := r.GetConfig(id)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(cfg.Status, "ACTIVE") {
		return nil, fmt.Errorf("model %q has status %q (must be ACTIVE)", cfg.ID, cfg.Status)
	}
	switch strings.ToLower(cfg.Provider) {
	case "", "openai_compatible", "ollama", "openai", "vllm", "litellm":
		return NewOpenAICompatClient(cfg, r.httpClient)
	default:
		return nil, fmt.Errorf("unsupported provider %q for model %q", cfg.Provider, cfg.ID)
	}
}

// Default returns the default Provider.
func (r *Registry) Default() (Provider, error) {
	return r.Get(r.defaultID)
}

// ChatWithFallback calls the requested model and walks fallback_model_id once per hop on failure.
func (r *Registry) ChatWithFallback(ctx context.Context, modelID string, req ChatRequest) (ChatResponse, string, error) {
	if strings.TrimSpace(modelID) == "" {
		modelID = r.defaultID
	}
	visited := make([]string, 0, 3)
	currID := modelID

	var lastErr error
	for currID != "" {
		if slices.Contains(visited, currID) {
			break
		}
		visited = append(visited, currID)

		p, err := r.Get(currID)
		if err != nil {
			lastErr = err
		} else {
			resp, err := p.Chat(ctx, req)
			if err == nil {
				return resp, currID, nil
			}
			lastErr = err
		}

		cfg, cfgErr := r.GetConfig(currID)
		if cfgErr != nil || cfg.FallbackModelID == "" {
			break
		}
		currID = cfg.FallbackModelID
	}

	return ChatResponse{}, "", fmt.Errorf("all model attempts failed (%s): %w", strings.Join(visited, " -> "), lastErr)
}
