package flipt

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Operators of the targeting rules. The segments use the operators of Flipt, as <type>.<operator>.
const (
	opAnySegment  = "anySegment"
	opAllSegments = "allSegments"
)

// Methods of the splits.
const (
	methodVariant   = "flipt"
	methodThreshold = "flipt-threshold"
)

const (
	kindRule      = "rule"
	kindSegment   = "segment"
	kindThreshold = "threshold"
)

// Names of the variations of a boolean flag.
const (
	variationOn  = "enabled"
	variationOff = "disabled"
)

// Keys of the "extra" maps.
const (
	extraNamespace   = "namespace"
	extraType        = "type"
	extraName        = "name"
	extraDescription = "description"
	extraAttachments = "attachments" // by variation
	extraVariantIDs  = "variantIds"  // by variation, of the default variants: SDKs list them
	extraKey         = "key"         // of a segment, when it is not the one used in the file
)

// Import implements vendors.Vendor.
func (Vendor) Import(raw []byte) (*flagfile.File, []vendors.Warning, error) {
	doc, err := parseNative(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid Flipt snapshot: %w", err)
	}
	im := &importer{segments: map[string]string{}, warned: map[string]bool{}, file: &flagfile.File{
		FormatVersion: flagfile.CurrentVersion,
		Source:        flagfile.Source{Vendor: Name, Environment: doc.Namespace.Key},
		Extra:         map[string]any{extraNamespace: doc.Namespace.Key},
		Segments:      map[string]*flagfile.Segment{},
		Flags:         map[string]*flagfile.Flag{},
	}}
	known := doc.Version != ""
	if _, err := behaviourOf(doc.Version); err != nil {
		return nil, nil, fmt.Errorf("invalid Flipt snapshot: %w", err)
	}
	im.file.Source.Version = strings.TrimPrefix(doc.Version, "v")
	if !known {
		im.file.Source.Version = formatVersion(raw)
	}
	im.api = answersOf(im.file)
	for _, f := range doc.Flags {
		if im.file.Flags[*f.Key] != nil {
			im.warn(*f.Key, "", "defined twice: like in Flipt, the last definition is used")
		}
		im.file.Flags[*f.Key] = im.flag(f)
	}
	im.checkVersion(known)
	slices.SortStableFunc(im.warnings, func(a, b vendors.Warning) int {
		return cmp.Compare(a.Segment+a.Flag+a.Message, b.Segment+b.Flag+b.Message)
	})
	return im.file, im.warnings, nil
}

type importer struct {
	file     *flagfile.File
	api      behaviour
	segments map[string]string // key in the file, by definition
	warnings []vendors.Warning
	warned   map[string]bool
}

func (im *importer) warn(flag, segment, message string) {
	id := flag + "\x00" + segment + "\x00" + message
	if !im.warned[id] {
		im.warned[id] = true
		im.warnings = append(im.warnings, vendors.Warning{Flag: flag, Segment: segment, Message: message})
	}
}

func (im *importer) flag(n *nativeFlag) *flagfile.Flag {
	f := &flagfile.Flag{Variations: map[string]any{}, Extra: map[string]any{extraType: n.Type}}
	if *n.Name != *n.Key {
		f.Extra[extraName] = *n.Name
	}
	if n.Description == nil {
		f.Extra[extraDescription] = nil // SDKs list it only when it is there
	} else if *n.Description != "" {
		f.Extra[extraDescription] = *n.Description
	}
	if n.Type == typeBoolean {
		im.boolean(n, f)
		return f
	}
	if n.Type != typeVariant {
		im.warn(*n.Key, "", fmt.Sprintf("unknown type %q, read as a variant flag", n.Type))
	}
	if len(n.Rollouts) > 0 {
		im.warn(*n.Key, "", "a variant flag has rollouts: like in Flipt, they are ignored")
	}
	f.DefaultRule = &flagfile.Rule{}
	if n.Default != nil {
		name := variant(f, *n.Default.Key, n.Default.Attachment)
		f.DefaultRule.Variation, f.OffVariation = &name, &name
		f.Extra[extraVariantIDs] = map[string]any{name: *n.Default.ID}
	}
	f.Disable = !*n.Enabled
	if f.Disable && f.OffVariation == nil {
		f.Extra[flagfile.ExtraOffIsDefault] = true // no variant at all
	}
	for i := range n.Rules {
		r := &n.Rules[i]
		f.Targeting = append(f.Targeting, flagfile.Rule{Kind: kindRule, If: im.audience(*n.Key, *r.Operator, r.Segments)})
		im.distribute(n, f, r, &f.Targeting[i])
	}
	return f
}

// distribute sets what a rule serves. When it has no share, everybody gets the default variant.
func (im *importer) distribute(n *nativeFlag, f *flagfile.Flag, r *nativeRule, out *flagfile.Rule) {
	split := &flagfile.Split{Method: methodVariant}
	shares := make([]share, 0, len(r.Distributions))
	positive := false
	for _, d := range r.Distributions {
		positive = positive || *d.Rollout > 0
		b := flagfile.Bucket{Variation: variant(f, *d.VariantKey, d.Attachment), Weight: *d.Rollout}
		split.Buckets, shares = append(split.Buckets, b), append(shares, share{b.Variation, b.Weight})
	}
	if positive {
		if n := len(r.Segments); !im.api.second && repeated(shares, n) {
			split.Buckets = split.Buckets[:len(shares)/n]
			split.Extra = map[string]any{extraRepeat: n}
		}
		out.Split, out.OnMiss = split, flagfile.OnMissDefault
		return
	}
	if len(r.Distributions) == 0 && im.api.needsShare {
		im.warn(*n.Key, "", "a rule has no distribution: the users match without a variant, like for the SDKs that evaluate "+
			"locally. The server of Flipt before 1.41.2, with its flags in files, answered an error instead")
	}
	out.Variation = f.DefaultRule.Variation
}

// variant registers a variant, and gives its name in the file.
func variant(f *flagfile.Flag, key string, attachment *string) string {
	attachments, _ := f.Extra[extraAttachments].(map[string]any)
	// An empty attachment is left out of the file, and false says that the document had none: SDKs show the difference.
	var stored any
	if attachment == nil {
		stored = false
	} else if *attachment != "" {
		stored = *attachment
	}
	base := key
	if base == "" {
		base = "empty"
	}
	name := base
	for i := 2; ; i++ {
		v, ok := f.Variations[name]
		if !ok {
			break
		}
		if v == key && attachments[name] == stored {
			return name
		}
		name = base + "-" + strconv.Itoa(i)
	}
	f.Variations[name] = key
	f.VariationOrder = append(f.VariationOrder, name)
	if stored != nil {
		if attachments == nil {
			attachments = map[string]any{}
			f.Extra[extraAttachments] = attachments
		}
		attachments[name] = stored
	}
	return name
}

func (im *importer) boolean(n *nativeFlag, f *flagfile.Flag) {
	if len(n.Rules) > 0 {
		im.warn(*n.Key, "", "a boolean flag has rules: like in Flipt, they are ignored")
	}
	f.Variations = map[string]any{variationOn: true, variationOff: false}
	f.VariationOrder = []string{variationOn, variationOff}
	f.DefaultRule = &flagfile.Rule{Variation: flagfile.Ptr(boolean(*n.Enabled))}
	for _, r := range n.Rollouts {
		switch {
		case r.Threshold != nil:
			f.Targeting = append(f.Targeting, flagfile.Rule{Kind: kindThreshold, Split: &flagfile.Split{
				Method:  methodThreshold,
				Buckets: []flagfile.Bucket{{Variation: boolean(*r.Threshold.Value), Weight: *r.Threshold.Percentage}},
			}})
		case r.Segment != nil:
			operator := operatorOr // unlike in a rule, it can be missing
			if r.Segment.Operator != nil {
				operator = *r.Segment.Operator
			}
			f.Targeting = append(f.Targeting, flagfile.Rule{
				Kind: kindSegment, If: im.audience(*n.Key, operator, r.Segment.Segments),
				Variation: flagfile.Ptr(boolean(*r.Segment.Value)),
			})
		default:
			// It must stay: a disabled flag gives another reason when it has no rollout at all.
			im.warn(*n.Key, "", fmt.Sprintf("a rollout of type %q is empty: like in Flipt, it is ignored. It is kept as a "+
				"threshold of 0%%", r.Type))
			f.Targeting = append(f.Targeting, flagfile.Rule{Kind: kindThreshold, Split: &flagfile.Split{
				Method: methodThreshold, Buckets: []flagfile.Bucket{{Variation: boolean(*n.Enabled)}},
			}})
		}
	}
}

func boolean(b bool) string {
	if b {
		return variationOn
	}
	return variationOff
}

// audience converts the segments of a rule.
func (im *importer) audience(flag, operator string, list []nativeSegment) *flagfile.Condition {
	c := &flagfile.Condition{Op: opAnySegment, Values: []any{}}
	if operator == operatorAnd {
		c.Op = opAllSegments
	} else if operator != operatorOr {
		im.warn(flag, "", fmt.Sprintf("unknown segment operator %q, read as OR", operator))
	}
	for i := range list {
		c.Values = append(c.Values, im.segment(flag, &list[i]))
		if slices.ContainsFunc(list[:i], func(s nativeSegment) bool { return *s.Key == *list[i].Key }) {
			im.warn(flag, "", fmt.Sprintf("a rule has several segments with the key %q (some servers of Flipt lose the keys): "+
				"like today, the SDKs that evaluate locally only use the last one, and the evaluation API uses them all",
				*list[i].Key))
		}
		if *list[i].Key == "" && len(list[i].Constraints) == 0 {
			im.warn(flag, "", "a segment has no key and no constraint, so it matches everybody. The snapshots of Flipt 1.38 "+
				"lose the first segment of each rollout: compare with the interface of Flipt, and correct the segment in the file")
		}
	}
	return c
}

// segment registers a segment, and gives its key in the file. The snapshot repeats it in each rule.
func (im *importer) segment(flag string, n *nativeSegment) string {
	id, err := json.Marshal([]any{*n.Key, n.Name, n.Description, *n.MatchType, definitions(n.Constraints)})
	if err != nil {
		id = []byte(*n.Key)
	}
	if key, ok := im.segments[string(id)]; ok {
		return key
	}
	base := *n.Key
	if base == "" {
		base = flag + "-segment"
	}
	key := base
	for i := 2; im.file.Segments[key] != nil; i++ {
		key = base + "-" + strconv.Itoa(i)
	}
	im.segments[string(id)] = key
	s := &flagfile.Segment{Name: string(n.Name), Extra: map[string]any{}}
	if key != *n.Key {
		s.Extra[extraKey] = *n.Key
	}
	if n.Description != "" {
		s.Extra[extraDescription] = string(n.Description)
	}
	im.file.Segments[key] = s
	list := make([]flagfile.Condition, len(n.Constraints))
	for i, c := range n.Constraints {
		list[i] = flagfile.Condition{
			Op: constraintType(*c.Type) + "." + *c.Operator, Attribute: *c.Property, Values: []any{*c.Value},
		}
		for _, problem := range checkConstraint(&list[i]) {
			im.warn("", key, problem)
		}
	}
	rule := flagfile.SegmentRule{If: &flagfile.Condition{All: list}}
	if *n.MatchType != matchAll {
		rule.If = &flagfile.Condition{Any: list}
	}
	if len(list) == 0 {
		rule.If = nil // everybody
	}
	s.Rules = []flagfile.SegmentRule{rule}
	return key
}

func definitions(list []nativeConstraint) [][4]string {
	out := make([][4]string, len(list))
	for i, c := range list {
		out[i] = [4]string{*c.Type, *c.Property, *c.Operator, *c.Value}
	}
	return out
}
