// Copyright (c) 2026 clxtch.dev
package catalog

type PackPlan struct {
	Source   string            `json:"source"`
	Project  string            `json:"project"`
	Version  string            `json:"version"`
	Ref      string            `json:"ref"`
	Label    string            `json:"label"`
	Policy   string            `json:"policy"`
	Format   string            `json:"format"`
	Asset    Release           `json:"asset"`
	Previous map[string]string `json:"previous,omitempty"`
}
