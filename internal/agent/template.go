package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ValidRoles enumerates the allowed AntOrc agent roles from Flow 2.
var ValidRoles = []string{
	"viewer",
	"commenter",
	"suggester",
	"editor",
	"reviewer_with_veto",
	"doc_steward",
	"roster_agent",
}

// ValidTransportModes enumerates normalized transport modes aligned with 001_initial_schema.sql.
var ValidTransportModes = []string{
	"PUSH_WEBHOOK",
	"PUSH_SSE",
	"PUSH_WS",
	"PULL_MCP",
	"MANUAL",
}

var slugRegexp = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// Template defines a reusable AntOrc agent blueprint (AntTemplate).
type Template struct {
	Name                 string   `yaml:"name" json:"name"`
	Role                 string   `yaml:"role" json:"role"`
	ExpertiseTags        []string `yaml:"expertise_tags" json:"expertise_tags"`
	Description          string   `yaml:"description" json:"description"`
	Capabilities         []string `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
	DefaultModelConfigID string   `yaml:"default_model_config_id" json:"default_model_config_id"`
	TransportMode        string   `yaml:"transport_mode,omitempty" json:"transport_mode,omitempty"`
	DefaultPermissions   []string `yaml:"default_permissions" json:"default_permissions"`
	SystemPrompt         string   `yaml:"system_prompt" json:"system_prompt"`
}

// NormalizeAndValidate applies defaults and verifies AntTemplate invariants.
func (t *Template) NormalizeAndValidate() error {
	t.Name = strings.TrimSpace(t.Name)
	t.Role = strings.TrimSpace(t.Role)
	t.Description = strings.TrimSpace(t.Description)
	t.SystemPrompt = strings.TrimSpace(t.SystemPrompt)
	t.DefaultModelConfigID = strings.TrimSpace(t.DefaultModelConfigID)

	if !slugRegexp.MatchString(t.Name) {
		return fmt.Errorf("name %q must be lowercase kebab-case (e.g. \"postgres-migration-reviewer\")", t.Name)
	}
	if !slices.Contains(ValidRoles, t.Role) {
		return fmt.Errorf("role %q is invalid; must be one of: %s", t.Role, strings.Join(ValidRoles, ", "))
	}
	if len(t.ExpertiseTags) < 1 {
		return fmt.Errorf("expertise_tags must contain at least 1 tag")
	}
	for i, tag := range t.ExpertiseTags {
		t.ExpertiseTags[i] = strings.ToLower(strings.TrimSpace(tag))
		if t.ExpertiseTags[i] == "" {
			return fmt.Errorf("expertise_tags[%d] cannot be empty", i)
		}
	}
	if t.Description == "" {
		return fmt.Errorf("description is required")
	}
	if t.SystemPrompt == "" {
		return fmt.Errorf("system_prompt is required")
	}
	if t.TransportMode == "" {
		t.TransportMode = "PULL_MCP"
	} else {
		t.TransportMode = strings.ToUpper(strings.TrimSpace(t.TransportMode))
		if !slices.Contains(ValidTransportModes, t.TransportMode) {
			return fmt.Errorf("transport_mode %q is invalid; must be one of: %s", t.TransportMode, strings.Join(ValidTransportModes, ", "))
		}
	}
	if len(t.DefaultPermissions) == 0 {
		t.DefaultPermissions = defaultPermsForRole(t.Role)
	}
	return nil
}

func defaultPermsForRole(role string) []string {
	switch role {
	case "viewer":
		return []string{"viewer"}
	case "commenter":
		return []string{"commenter"}
	case "suggester":
		return []string{"commenter", "suggester"}
	case "editor":
		return []string{"commenter", "suggester", "editor"}
	case "reviewer_with_veto":
		return []string{"commenter", "reviewer_with_veto"}
	case "doc_steward":
		return []string{"commenter", "doc_steward"}
	case "roster_agent":
		return []string{"viewer", "roster_agent"}
	default:
		return []string{"commenter"}
	}
}

// LoadTemplate reads and validates a single agent YAML file.
func LoadTemplate(path string) (Template, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Template{}, fmt.Errorf("read agent template %q: %w", path, err)
	}
	var tpl Template
	if err := yaml.Unmarshal(data, &tpl); err != nil {
		return Template{}, fmt.Errorf("parse agent template %q: %w", path, err)
	}
	if err := tpl.NormalizeAndValidate(); err != nil {
		return Template{}, fmt.Errorf("validate agent template %q: %w", path, err)
	}
	return tpl, nil
}

// LoadTemplateByName loads <dir>/<name>.yaml (or .yml).
func LoadTemplateByName(dir, name string) (Template, error) {
	for _, ext := range []string{".yaml", ".yml"} {
		candidate := filepath.Join(dir, name+ext)
		if _, err := os.Stat(candidate); err == nil {
			return LoadTemplate(candidate)
		}
	}
	return Template{}, fmt.Errorf("agent template %q not found in %s", name, dir)
}

// SaveTemplate validates and persists an AntTemplate as <dir>/<name>.yaml.
func SaveTemplate(dir string, tpl Template) (string, error) {
	if err := tpl.NormalizeAndValidate(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create agents dir %q: %w", dir, err)
	}
	data, err := yaml.Marshal(tpl)
	if err != nil {
		return "", fmt.Errorf("marshal agent template: %w", err)
	}
	outPath := filepath.Join(dir, tpl.Name+".yaml")
	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		return "", fmt.Errorf("write agent template %q: %w", outPath, err)
	}
	return outPath, nil
}

// ListTemplates loads all valid YAML templates in dir sorted by name.
func ListTemplates(dir string) ([]Template, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read agents dir %q: %w", dir, err)
	}
	var templates []Template
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		tpl, err := LoadTemplate(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		templates = append(templates, tpl)
	}
	sort.Slice(templates, func(i, j int) bool {
		return templates[i].Name < templates[j].Name
	})
	return templates, nil
}
