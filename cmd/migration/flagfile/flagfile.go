// Package flagfile defines the extended GO Feature Flag file written by the importers.
//
// It follows the vocabulary of the GO Feature Flag file (variations, targeting, defaultRule, disable, metadata) and
// adds what is needed to give the same answer as the vendor the flags come from: ordered buckets, the bucketing method,
// typed conditions, off variation, multi-level requirements and segments. Only cmd/migration evaluates those
// additions; modules/core and the public schema do not know about them.
package flagfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// CurrentVersion is the version of the extended format.
const CurrentVersion = 1

// File is the content of an imported environment.
type File struct {
	FormatVersion int                 `json:"formatVersion" yaml:"formatVersion"`
	Source        Source              `json:"source" yaml:"source"`
	Extra         map[string]any      `json:"extra,omitempty" yaml:"extra,omitempty"`
	Segments      map[string]*Segment `json:"segments,omitempty" yaml:"segments,omitempty"`
	Flags         map[string]*Flag    `json:"flags" yaml:"flags"`

	// ModifiedAt is when the file was last written. It is set by the service, and never saved.
	ModifiedAt time.Time `json:"-" yaml:"-"`
}

// Source says where the flags come from. Vendor selects the dialect used to evaluate the file.
type Source struct {
	Vendor  string `json:"vendor" yaml:"vendor"`
	Project string `json:"project,omitempty" yaml:"project,omitempty"`
	// Environment is the name in the document of the vendor, or the label given to the import when it has none. The
	// segments of Flagsmith can read it, except when extra.environmentName says what they read.
	Environment string `json:"environment,omitempty" yaml:"environment,omitempty"`
	// Version is the version of the vendor's server, when the answers of its API depend on it.
	Version    string    `json:"version,omitempty" yaml:"version,omitempty"`
	ImportedAt time.Time `json:"importedAt,omitzero" yaml:"importedAt,omitempty"`
}

// Flag is a feature flag. Evaluation order: disable, requires, targeting (first match wins), defaultRule.
type Flag struct {
	Variations map[string]any `json:"variations" yaml:"variations"`
	// VariationOrder keeps the order of the variations, for vendors that identify them by index.
	VariationOrder []string `json:"variationOrder,omitempty" yaml:"variationOrder,omitempty"`
	Disable        bool     `json:"disable,omitempty" yaml:"disable,omitempty"`
	// OffVariation is served when the flag is disabled or a requirement is not met. When it is missing, a disabled
	// boolean flag serves false and another disabled flag is refused, except the ones with ExtraOffIsDefault; a
	// requirement that is not met gives the default value of the application.
	OffVariation *string        `json:"offVariation,omitempty" yaml:"offVariation,omitempty"`
	Requires     []Requirement  `json:"requires,omitempty" yaml:"requires,omitempty"`
	Targeting    []Rule         `json:"targeting,omitempty" yaml:"targeting,omitempty"`
	DefaultRule  *Rule          `json:"defaultRule,omitempty" yaml:"defaultRule,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	// Extra holds vendor fields that are sent back to the SDKs. A field that changes an answer must be read by the
	// dialect too, never only by the renderer.
	Extra map[string]any `json:"extra,omitempty" yaml:"extra,omitempty"`
}

// Requirement is a condition on the answer of another flag.
type Requirement struct {
	Flag       string         `json:"flag" yaml:"flag"`
	Variations []string       `json:"variations,omitempty" yaml:"variations,omitempty"`
	Extra      map[string]any `json:"extra,omitempty" yaml:"extra,omitempty"`
}

// Rule gives a variation, or a split between several, to the users matching If. A nil If matches everybody.
type Rule struct {
	Name string     `json:"name,omitempty" yaml:"name,omitempty"`
	Kind string     `json:"kind,omitempty" yaml:"kind,omitempty"`
	If   *Condition `json:"if,omitempty" yaml:"if,omitempty"`
	// Flag serves the answer of another flag. Variation and Split are only used when that flag does not exist.
	Flag      string         `json:"flag,omitempty" yaml:"flag,omitempty"`
	Variation *string        `json:"variation,omitempty" yaml:"variation,omitempty"`
	Split     *Split         `json:"split,omitempty" yaml:"split,omitempty"`
	OnMiss    string         `json:"onMiss,omitempty" yaml:"onMiss,omitempty"`
	Extra     map[string]any `json:"extra,omitempty" yaml:"extra,omitempty"`
}

// Values of Rule.OnMiss: what happens when the rule matches but its split gives no variation.
const (
	OnMissNext    = ""        // try the next rule
	OnMissDefault = "default" // go straight to the default rule
	OnMissOff     = "off"     // serve the off variation
)

// Condition is a tree: exactly one of All, Any, Not or Op is set. The empty condition is true.
type Condition struct {
	All []Condition `json:"all,omitempty" yaml:"all,omitempty"`
	Any []Condition `json:"any,omitempty" yaml:"any,omitempty"`
	Not *Condition  `json:"not,omitempty" yaml:"not,omitempty"`

	// Op is an operator of the dialect.
	Op        string         `json:"op,omitempty" yaml:"op,omitempty"`
	Kind      string         `json:"contextKind,omitempty" yaml:"contextKind,omitempty"`
	Attribute string         `json:"attribute,omitempty" yaml:"attribute,omitempty"`
	Values    []any          `json:"values,omitempty" yaml:"values,omitempty,flow"`
	Negate    bool           `json:"negate,omitempty" yaml:"negate,omitempty"`
	Split     *Split         `json:"split,omitempty" yaml:"split,omitempty"`
	Extra     map[string]any `json:"extra,omitempty" yaml:"extra,omitempty"`
}

// Split shares users between ordered buckets.
type Split struct {
	// Method is the bucketing method of the dialect (hash function and scale).
	Method    string         `json:"method" yaml:"method"`
	Kind      string         `json:"contextKind,omitempty" yaml:"contextKind,omitempty"`
	Attribute string         `json:"attribute,omitempty" yaml:"attribute,omitempty"`
	Salt      string         `json:"salt,omitempty" yaml:"salt,omitempty"`
	Seed      *int64         `json:"seed,omitempty" yaml:"seed,omitempty"`
	Buckets   []Bucket       `json:"buckets,omitempty" yaml:"buckets,omitempty"`
	Extra     map[string]any `json:"extra,omitempty" yaml:"extra,omitempty"`
}

// Bucket is a share of a split. Weight uses the scale of the bucketing method.
type Bucket struct {
	Variation string         `json:"variation,omitempty" yaml:"variation,omitempty"`
	Weight    float64        `json:"weight" yaml:"weight"`
	Extra     map[string]any `json:"extra,omitempty" yaml:"extra,omitempty"`
}

// Segment is a reusable audience. The first matching rule decides; without a match the user is out.
type Segment struct {
	Name  string         `json:"name,omitempty" yaml:"name,omitempty"`
	Rules []SegmentRule  `json:"rules,omitempty" yaml:"rules,omitempty"`
	Extra map[string]any `json:"extra,omitempty" yaml:"extra,omitempty"`
}

// SegmentRule includes, or excludes, the users matching If.
type SegmentRule struct {
	Name    string         `json:"name,omitempty" yaml:"name,omitempty"`
	Kind    string         `json:"kind,omitempty" yaml:"kind,omitempty"`
	If      *Condition     `json:"if,omitempty" yaml:"if,omitempty"`
	Exclude bool           `json:"exclude,omitempty" yaml:"exclude,omitempty"`
	Extra   map[string]any `json:"extra,omitempty" yaml:"extra,omitempty"`
}

// Ptr returns a pointer to v.
func Ptr[T any](v T) *T { return &v }

// Parse reads a YAML or JSON file. Every number becomes a float64, as in encoding/json, except in the variations: see
// DecodeValue.
func Parse(data []byte) (*File, error) {
	var f File
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	if len(trimmed) > 0 && trimmed[0] == '{' {
		if err := decodeStrict(data, &f); err != nil {
			return nil, fmt.Errorf("invalid flag file: %w", err)
		}
	} else {
		var tree any
		if err := yaml.Unmarshal(data, &tree); err != nil {
			return nil, fmt.Errorf("invalid flag file: %w", err)
		}
		// Going through JSON gives YAML and JSON files exactly the same types.
		asJSON, err := json.Marshal(tree)
		if err != nil {
			return nil, fmt.Errorf("invalid flag file: %w", err)
		}
		if err := decodeStrict(asJSON, &f); err != nil {
			return nil, fmt.Errorf("invalid flag file: %w", err)
		}
	}
	if f.FormatVersion != CurrentVersion {
		return nil, fmt.Errorf("unsupported flag file version %d, expected %d", f.FormatVersion, CurrentVersion)
	}
	if f.Flags == nil {
		f.Flags = map[string]*Flag{}
	}
	return &f, nil
}

// decodeStrict refuses the names that do not exist: with "disabled" instead of "disable", a flag would silently stay
// on.
func decodeStrict(data []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected text after the end of the file")
	}
	return nil
}

// Load reads a flag file from the disk.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the path is given by the operator
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Marshal writes the file as JSON or YAML ("json" or "yaml").
func (f *File) Marshal(format string) ([]byte, error) {
	if format == "json" {
		return json.MarshalIndent(f, "", "  ")
	}
	data, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tree, err := toYAML(dec)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(tree); err != nil {
		return nil, err
	}
	return buf.Bytes(), enc.Close()
}

// Save writes the file atomically, readable by its owner only. The extension selects the format.
func (f *File) Save(path string) error {
	format := "yaml"
	if strings.EqualFold(filepath.Ext(path), ".json") {
		format = "json"
	}
	data, err := f.Marshal(format)
	if err != nil {
		return err
	}
	return WriteAtomic(path, data)
}

// WriteAtomic replaces the file at path without ever exposing a partial content.
func WriteAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".migration-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
