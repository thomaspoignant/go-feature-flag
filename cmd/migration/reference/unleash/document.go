package unleash

import (
	"encoding/json"
	"fmt"
	"slices"
)

// document is the native definition, read again here so that nothing depends on the importer.
type document struct {
	flags    map[string]*flag
	names    []string
	segments map[int][]constraint
	// weightless are the flags having variants whose weights are all 0.
	weightless map[string]bool
}

type flag struct {
	Name         string       `json:"name"`
	Enabled      bool         `json:"enabled"`
	Strategies   []strategy   `json:"strategies"`
	Variants     []variant    `json:"variants"`
	Dependencies []dependency `json:"dependencies"`
}

type strategy struct {
	Name        string         `json:"name"`
	Constraints []constraint   `json:"constraints"`
	Parameters  map[string]any `json:"parameters"`
	Segments    []int          `json:"segments"`
	Variants    []variant      `json:"variants"`
}

type constraint struct {
	ContextName     string   `json:"contextName"`
	Operator        string   `json:"operator"`
	Values          []string `json:"values"`
	Value           string   `json:"value"`
	Inverted        bool     `json:"inverted"`
	CaseInsensitive bool     `json:"caseInsensitive"`
}

type variant struct {
	Name       string     `json:"name"`
	Weight     int        `json:"weight"`
	Stickiness string     `json:"stickiness"`
	Overrides  []override `json:"overrides"`
}

type override struct {
	ContextName string   `json:"contextName"`
	Values      []string `json:"values"`
}

type dependency struct {
	Feature  string   `json:"feature"`
	Enabled  *bool    `json:"enabled"`
	Variants []string `json:"variants"`
}

func readDocument(raw []byte) (*document, error) {
	var in struct {
		Features []*flag `json:"features"`
		Segments []struct {
			ID          int          `json:"id"`
			Constraints []constraint `json:"constraints"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("invalid Unleash document: %w", err)
	}
	d := &document{flags: map[string]*flag{}, segments: map[int][]constraint{}, weightless: map[string]bool{}}
	for _, s := range in.Segments {
		d.segments[s.ID] = s.Constraints
	}
	for _, f := range in.Features {
		if f == nil {
			continue
		}
		if d.flags[f.Name] == nil {
			d.names = append(d.names, f.Name)
		}
		d.flags[f.Name] = f
		weightless := withoutWeight(f.Variants)
		for _, s := range f.Strategies {
			weightless = weightless || withoutWeight(s.Variants)
		}
		d.weightless[f.Name] = weightless
	}
	return d, nil
}

// reachesWeightless tells if the SDK can look at variants without weight to answer for a flag.
func (d *document) reachesWeightless(name string) bool {
	if d.weightless[name] {
		return true
	}
	f := d.flags[name]
	return f != nil && slices.ContainsFunc(f.Dependencies, func(p dependency) bool { return d.weightless[p.Feature] })
}

func withoutWeight(variants []variant) bool {
	total := 0
	for _, v := range variants {
		total += v.Weight
	}
	return len(variants) > 0 && total == 0
}
