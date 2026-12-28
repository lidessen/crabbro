package gatewayview

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/pkg/api"
)

type OffloadRule struct {
	ID         api.RuleID `json:"id"`
	Name       string     `json:"name"`
	Source     string     `json:"source"`
	Match      string     `json:"match"`
	Host       string     `json:"-"`
	Targets    []string   `json:"targets"`
	Enabled    bool       `json:"enabled"`
	CreatedAt  time.Time  `json:"-"`
	UsesClaude bool       `json:"-"`
}

func DescribeOffloadRules(rules []api.Rule) []OffloadRule {
	var offloads []OffloadRule
	for _, r := range rules {
		if !strings.Contains(r.Script, "crabbro.gateway-offload") {
			continue
		}
		doc, err := rule.ParseYAML(r.Script)
		if err != nil || doc.On.Request == nil || (doc.Request == nil && doc.Frame == nil) {
			continue
		}
		m := doc.On.Request
		offload := OffloadRule{ID: r.ID, Enabled: r.Enabled, Source: r.Source, Host: m.Host}
		if doc.Request != nil {
			offload.addStages(doc.Request.Pipeline)
		}
		if doc.Frame != nil {
			offload.addStages(doc.Frame.Pipeline)
		}
		if len(offload.Targets) == 0 {
			continue
		}
		path := m.Path
		if path == "" && m.PathPrefix != "" {
			path = m.PathPrefix + "*"
		}
		match := strings.TrimSpace(m.Method + " " + m.Host + path)
		if match == "" {
			match = "Any request"
		}
		name := r.Name
		if name == "" {
			name = string(r.ID)
		}
		offload.Name, offload.Match = name, match
		if r.Source != "file" {
			offload.CreatedAt = r.CreatedAt
		}
		offloads = append(offloads, offload)
	}
	return offloads
}

func (r *OffloadRule) addStages(stages []rule.Stage) {
	for _, stage := range stages {
		if stage.Uses == "crabbro.gateway-offload" {
			if groups, ok := stage.With["modelOverrides"].([]any); ok {
				for _, group := range groups {
					fields, _ := group.(map[string]any)
					r.addTarget(fields["target"])
				}
			} else {
				r.addTarget(stage.With["model"])
				if modelMap, ok := stage.With["modelMap"].(map[string]any); ok {
					keys := make([]string, 0, len(modelMap))
					for k := range modelMap {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					for _, k := range keys {
						r.addTarget(modelMap[k])
					}
				}
			}
			if stage.With["protocol"] == "anthropic-messages" && (r.Host == "" || strings.EqualFold(r.Host, "api.anthropic.com")) {
				r.UsesClaude = true
			}
		}
		if stage.Select != nil {
			for _, option := range stage.Select.Cases {
				r.addStages(option.Pipeline)
			}
			if stage.Select.Default != nil {
				r.addStages(stage.Select.Default.Pipeline)
			}
		}
	}
}

func (r *OffloadRule) addTarget(value any) {
	target, _ := value.(string)
	if target == "" {
		return
	}
	if !slices.Contains(r.Targets, target) {
		r.Targets = append(r.Targets, target)
	}
}
