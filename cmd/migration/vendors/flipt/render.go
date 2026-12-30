package flipt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Render implements vendors.Vendor. The document is the snapshot of the namespace.
func (Vendor) Render(file *flagfile.File) ([]byte, error) {
	file, err := dialect{}.Resolve(file)
	if err != nil {
		return nil, err
	}
	doc := nativeSnapshot{Namespace: &nativeNamespace{Key: namespaceOf(file)}, Flags: []*nativeFlag{}}
	for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
		n, err := renderFlag(file, key)
		if err != nil {
			return nil, fmt.Errorf("flag %q: %w", key, err)
		}
		doc.Flags = append(doc.Flags, n)
	}
	// The dates are not part of the digest: every copy of this service gives the same one.
	content, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(content)
	doc.Digest = hex.EncodeToString(sum[:20]) // same length as the one of Flipt
	written := file.ModifiedAt
	if written.IsZero() {
		written = file.Source.ImportedAt
	}
	if !written.IsZero() {
		for _, f := range doc.Flags {
			f.CreatedAt = lax(written.UTC().Format("2006-01-02T15:04:05.000000Z"))
			f.UpdatedAt = f.CreatedAt
		}
	}
	return json.Marshal(doc)
}

// digestOf reads the digest of a rendered snapshot.
func digestOf(snap *vendors.Snapshot) string {
	digest, _ := snap.Derived("flipt-digest", func() any {
		var doc struct {
			Digest string `json:"digest"`
		}
		_ = json.Unmarshal(snap.Payload, &doc) // made by Render
		return doc.Digest
	}).(string)
	return digest
}

func namespaceOf(file *flagfile.File) string {
	if ns := text(file.Extra, extraNamespace); ns != "" {
		return ns
	}
	return defaultNamespace
}

func text(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func isBoolean(f *flagfile.Flag) bool { return text(f.Extra, extraType) == typeBoolean }

func renderFlag(file *flagfile.File, key string) (*nativeFlag, error) {
	f := file.Flags[key]
	if f == nil {
		return nil, errors.New("the definition is empty")
	}
	n := &nativeFlag{
		Key: &key, Name: flagfile.Ptr(text(f.Extra, extraName)), Type: typeVariant,
		Rules: []nativeRule{}, Rollouts: []*nativeRollout{},
	}
	if _, ok := f.Extra[extraName].(string); !ok {
		n.Name = &key
	}
	if d, ok := f.Extra[extraDescription]; !ok || d != nil {
		n.Description = flagfile.Ptr(text(f.Extra, extraDescription))
	}
	if len(f.Requires) > 0 {
		return nil, errors.New("requires does not exist in Flipt")
	}
	d := f.DefaultRule
	if d == nil {
		d = &flagfile.Rule{}
	}
	if d.If != nil || d.Split != nil {
		return nil, errors.New("the default rule of a Flipt flag only has a variation")
	}
	final := d.Variation
	if f.Disable {
		final = f.OffVariation
	}
	if isBoolean(f) {
		return n, renderBoolean(file, f, n, final)
	}
	n.Enabled = flagfile.Ptr(!f.Disable)
	if final != nil {
		v, _, err := variantOf(f, *final)
		if err != nil {
			return nil, err
		}
		ids, _ := f.Extra[extraVariantIDs].(map[string]any)
		id, ok := ids[*final].(string)
		if !ok {
			id = key + "/" + *final
		}
		n.Default = &nativeVariant{ID: &id, Key: &v, Attachment: sentAttachment(f, *final)}
	}
	for i := range f.Targeting {
		r, err := renderRule(file, f, &f.Targeting[i], key+"/"+strconv.Itoa(i+1))
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		r.Rank = rank(i + 1)
		n.Rules = append(n.Rules, r)
	}
	return n, nil
}

func variantOf(f *flagfile.Flag, name string) (key, attachment string, err error) {
	key, ok := f.Variations[name].(string)
	if !ok {
		return "", "", fmt.Errorf("the variation %q must exist and be the key of a variant", name)
	}
	attachments, _ := f.Extra[extraAttachments].(map[string]any)
	return key, text(attachments, name), nil
}

// sentAttachment is nil when the document had no attachment at all.
func sentAttachment(f *flagfile.Flag, name string) *string {
	attachments, _ := f.Extra[extraAttachments].(map[string]any)
	if attachments[name] == false {
		return nil
	}
	return flagfile.Ptr(text(attachments, name))
}

func renderRule(file *flagfile.File, f *flagfile.Flag, r *flagfile.Rule, id string) (nativeRule, error) {
	out := nativeRule{ID: lax(id), Distributions: []nativeDistribution{}}
	var err error
	if out.Operator, out.Segments, err = renderAudience(file, r.If); err != nil {
		return out, err
	}
	var buckets []flagfile.Bucket
	switch {
	case r.Split != nil:
		if r.Split.Method != methodVariant || r.Split.Salt != "" || r.OnMiss != flagfile.OnMissDefault {
			return out, fmt.Errorf("a split needs the method %q, no salt and onMiss: %s", methodVariant, flagfile.OnMissDefault)
		}
		repeat, err := repeatOf(r.Split)
		if err != nil {
			return out, err
		}
		buckets = slices.Repeat(r.Split.Buckets, repeat)
	case r.Variation != nil:
		buckets = []flagfile.Bucket{{Variation: *r.Variation, Weight: 100}}
	}
	for i, b := range buckets {
		if math.IsNaN(b.Weight) || math.IsInf(b.Weight, 0) {
			return out, errors.New("a weight is not a number")
		}
		v, _, err := variantOf(f, b.Variation)
		if err != nil {
			return out, err
		}
		out.Distributions = append(out.Distributions, nativeDistribution{
			ID: lax(id + "/" + strconv.Itoa(i+1)), RuleID: lax(id), VariantID: lax(b.Variation), VariantKey: &v,
			Attachment: sentAttachment(f, b.Variation), Rollout: &b.Weight,
		})
	}
	return out, nil
}

func renderBoolean(file *flagfile.File, f *flagfile.Flag, n *nativeFlag, final *string) error {
	n.Type, n.Enabled = typeBoolean, flagfile.Ptr(false)
	value := func(name string) (*bool, error) {
		v, ok := f.Variations[name].(bool)
		if !ok {
			return nil, fmt.Errorf("the variation %q must exist and be true or false", name)
		}
		return &v, nil
	}
	var err error
	if final != nil {
		if n.Enabled, err = value(*final); err != nil {
			return err
		}
	}
	for i := range f.Targeting {
		r := &f.Targeting[i]
		out := &nativeRollout{Rank: rank(i + 1)}
		switch {
		case r.Split != nil:
			if r.If != nil || r.Split.Method != methodThreshold || r.Split.Salt != "" || len(r.Split.Buckets) != 1 ||
				r.OnMiss != flagfile.OnMissNext {
				return fmt.Errorf("rule %d: a threshold is for everybody, and has the method %q and one bucket", i+1,
					methodThreshold)
			}
			b := r.Split.Buckets[0]
			if math.IsNaN(b.Weight) || math.IsInf(b.Weight, 0) {
				return fmt.Errorf("rule %d: the weight is not a number", i+1)
			}
			out.Type, out.Threshold = rolloutThreshold, &nativeThreshold{Percentage: &b.Weight}
			out.Threshold.Value, err = value(b.Variation)
		case r.Variation != nil:
			out.Type, out.Segment = rolloutSegment, &nativeRolloutSegment{}
			if out.Segment.Operator, out.Segment.Segments, err = renderAudience(file, r.If); err == nil {
				out.Segment.Value, err = value(*r.Variation)
			}
		default:
			err = errors.New("a variation or a split is needed")
		}
		if err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
		n.Rollouts = append(n.Rollouts, out)
	}
	return nil
}

// segmentKeys reads the condition of a targeting rule.
func segmentKeys(c *flagfile.Condition) (keys []string, all bool, err error) {
	if c == nil {
		return nil, true, nil // everybody
	}
	if c.Op != opAnySegment && c.Op != opAllSegments || c.Negate || c.Split != nil {
		return nil, false, fmt.Errorf("rules of Flipt only target with %q or %q, put the conditions in a segment",
			opAnySegment, opAllSegments)
	}
	for _, v := range c.Values {
		key, ok := v.(string)
		if !ok {
			return nil, false, fmt.Errorf("the segment %v is not a text, add quotes", v)
		}
		keys = append(keys, key)
	}
	return keys, c.Op == opAllSegments, nil
}

func segmentKey(file *flagfile.File, key string) string {
	if s := file.Segments[key]; s != nil {
		if native, ok := s.Extra[extraKey].(string); ok {
			return native
		}
	}
	return key
}

func renderAudience(file *flagfile.File, c *flagfile.Condition) (*string, []nativeSegment, error) {
	keys, all, err := segmentKeys(c)
	if err != nil {
		return nil, nil, err
	}
	operator := operatorOr
	if all {
		operator = operatorAnd
	}
	out := make([]nativeSegment, 0, len(keys))
	for _, key := range keys {
		s := file.Segments[key]
		if s == nil {
			return nil, nil, fmt.Errorf("the segment %q does not exist", key)
		}
		n := nativeSegment{
			Key: flagfile.Ptr(segmentKey(file, key)), Name: lax(s.Name), Description: lax(text(s.Extra, extraDescription)),
			MatchType:   flagfile.Ptr(matchAll),
			Constraints: []nativeConstraint{},
		}
		list, one, err := constraints(s)
		if err != nil {
			return nil, nil, fmt.Errorf("segment %q: %w", key, err)
		}
		if one {
			*n.MatchType = matchAny
		}
		for i := range list {
			kind, operator, _ := strings.Cut(list[i].Op, ".")
			value, err := constraintValue(&list[i])
			if err != nil {
				return nil, nil, fmt.Errorf("segment %q: %w", key, err)
			}
			n.Constraints = append(n.Constraints, nativeConstraint{
				ID: lax(key + "/" + strconv.Itoa(i+1)), Type: flagfile.Ptr(nativeType(kind)), Property: &list[i].Attribute,
				Operator: &operator, Value: &value,
			})
		}
		out = append(out, n)
	}
	return &operator, out, nil
}

// constraints gives the constraints of a segment, and if one is enough.
func constraints(s *flagfile.Segment) (list []flagfile.Condition, one bool, err error) {
	if len(s.Rules) != 1 || s.Rules[0].Exclude {
		return nil, false, errors.New("a Flipt segment has exactly one rule, which includes users")
	}
	return flat(s.Rules[0].If)
}

func flat(c *flagfile.Condition) (list []flagfile.Condition, one bool, err error) {
	switch {
	case c == nil:
		return nil, false, nil
	case c.Op != "":
		list = []flagfile.Condition{*c}
	case len(c.All) > 0:
		list = c.All
	case len(c.Any) > 0:
		list, one = c.Any, true
	case c.Not != nil:
		return nil, false, errors.New(`"not" does not exist in Flipt`)
	}
	for i := range list {
		if list[i].Op == "" {
			return nil, false, errors.New("the conditions of a Flipt segment cannot be nested")
		}
	}
	return list, one, nil
}
