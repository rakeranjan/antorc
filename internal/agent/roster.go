package agent

import (
	"sort"
	"strings"

	"github.com/rakeranjan/antorc/internal/store"
)

// RosterSuggestion proposes an agent template from the catalog for a project.
type RosterSuggestion struct {
	AgentID           string   `json:"agent_id"`
	Name              string   `json:"name"`
	Role              string   `json:"role"`
	ModelConfigID     string   `json:"model_config_id"`
	SuggestedTokenCap int      `json:"suggested_token_cap"`
	MatchedTags       []string `json:"matched_tags,omitempty"`
	Reason            string   `json:"reason"`
	Score             int      `json:"score"`
}

// SuggestRoster matches registered agent templates against the project's goal
// and constraints using expertise_tags and description keywords.
func SuggestRoster(goal, constraints string, catalog []store.AgentCatalogItem) []RosterSuggestion {
	corpus := strings.ToLower(goal + " " + constraints)
	var suggestions []RosterSuggestion

	for _, agt := range catalog {
		if agt.Status != "" && agt.Status != "ACTIVE" {
			continue
		}
		score := 0
		var matched []string
		for _, tag := range agt.ExpertiseTags {
			clean := strings.ToLower(strings.TrimSpace(tag))
			if clean == "" {
				continue
			}
			for _, part := range strings.Split(clean, "-") {
				if len(part) >= 3 && strings.Contains(corpus, part) {
					score += 3
					matched = append(matched, tag)
					break
				}
			}
		}
		// Core baseline collaboration roles get a baseline relevance boost.
		switch agt.Role {
		case "editor":
			score += 2
		case "reviewer_with_veto":
			score += 2
		case "doc_steward":
			score += 1
		}

		capHint := 60000
		if agt.Role == "editor" {
			capHint = 80000
		} else if agt.Role == "doc_steward" {
			capHint = 30000
		}

		reason := agt.Description
		if len(matched) > 0 {
			reason = "Matched expertise [" + strings.Join(matched, ", ") + "]: " + agt.Description
		}

		suggestions = append(suggestions, RosterSuggestion{
			AgentID:           agt.ID,
			Name:              agt.Name,
			Role:              agt.Role,
			ModelConfigID:     agt.DefaultModelConfigID,
			SuggestedTokenCap: capHint,
			MatchedTags:       matched,
			Reason:            reason,
			Score:             score,
		})
	}

	sort.SliceStable(suggestions, func(i, j int) bool {
		if suggestions[i].Score != suggestions[j].Score {
			return suggestions[i].Score > suggestions[j].Score
		}
		return suggestions[i].Name < suggestions[j].Name
	})
	return suggestions
}
