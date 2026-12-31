package flipt

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The evaluation API of Flipt changed with its versions: source.version in the flag file says which one to follow, the
// newest one when it is missing. The SDKs that evaluate locally do not depend on it.

// versionField carries the version of the server in a downloaded snapshot. Flipt does not send it.
const versionField = "serverVersion"

// versionPattern accepts 2, 1.62, v1.62.2 and 2.14.3-rc.1.
//
//nolint:gochecknoglobals
var versionPattern = regexp.MustCompile(`^v?(\d{1,6})(?:\.(\d{1,6}))?(?:\.(\d{1,6}))?(?:\.\d+)*(?:[-+].*)?$`)

// First versions 1.x with a behaviour, found by asking the servers: 1.39.2 is 39_002.
const (
	releaseNotOneOf = 39_002
	releaseLenient  = 40_000
	releaseNoShare  = 41_002
)

// behaviour is what depends on the version in the evaluation API.
type behaviour struct {
	// refuses: a number, date or boolean that cannot be read gives an error. Since Flipt 1.40, it does not match.
	refuses bool
	// reversed: "isnotoneof" on numbers means "isoneof", before Flipt 1.39.2.
	reversed bool
	// needsShare: a rule without distribution gives an error when the flags are in files, before Flipt 1.41.2.
	needsShare bool
	// second is true since Flipt 2: the shares are scaled to 100%, and a disabled boolean flag without rollout has its own
	// reason.
	second bool
}

//nolint:gochecknoglobals
var newest = behaviour{second: true}

// behaviourOf reads a version. Without a minor version or a patch, it is the last one.
func behaviourOf(version string) (behaviour, error) {
	if version == "" {
		return newest, nil
	}
	m := versionPattern.FindStringSubmatch(version)
	if m == nil {
		return newest, fmt.Errorf("source.version: %q is not a version of Flipt, like 1.62.2", version)
	}
	major, _ := strconv.Atoi(m[1])
	minor, err := strconv.Atoi(m[2])
	if major >= 2 {
		return newest, nil
	}
	release := minor * 1000
	if m[3] == "" {
		release += 999
	} else if patch, err := strconv.Atoi(m[3]); err == nil {
		release += min(patch, 999)
	}
	before := func(first int) bool { return major == 0 || err == nil && release < first }
	return behaviour{
		refuses: before(releaseLenient), reversed: before(releaseNotOneOf), needsShare: before(releaseNoShare),
	}, nil
}

// answersOf is behaviourOf for a file already checked by Resolve.
func answersOf(file *flagfile.File) behaviour {
	b, _ := behaviourOf(file.Source.Version)
	return b
}

// withVersion writes the version of the server in a snapshot.
func withVersion(raw []byte, version string) ([]byte, error) {
	if version == "" {
		return raw, nil
	}
	if _, err := behaviourOf(version); err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return raw, nil //nolint:nilerr // Import explains what is wrong
	}
	if doc[versionField] != nil {
		doc[versionField], _ = json.Marshal(version) // a text
		return json.Marshal(doc)
	}
	start := bytes.IndexByte(raw, '{') + 1
	field := fmt.Sprintf("%q:%q", versionField, strings.TrimPrefix(version, "v"))
	if len(doc) > 0 {
		field += ","
	}
	return slices.Concat(raw[:start], []byte(field), raw[start:]), nil
}

// versionOf reads the answer of /meta/info. A server built by hand gives no version, only what changed in Flipt 2.
func versionOf(info []byte) string {
	var doc struct {
		Version string `json:"version"`
		Build   *struct {
			Version string `json:"version"`
		} `json:"build"`
	}
	if json.Unmarshal(info, &doc) != nil {
		return ""
	}
	version := doc.Version
	if doc.Build != nil {
		version = doc.Build.Version
	}
	if versionPattern.MatchString(version) && !strings.Contains(version, "dev") {
		return strings.TrimPrefix(version, "v")
	}
	if doc.Build != nil {
		return "2"
	}
	return ""
}

// The parts of a snapshot that depend on the version of the server.
type (
	formatSnapshot struct {
		Digest *string      `json:"digest"`
		Flags  []formatFlag `json:"flags"`
	}
	formatFlag struct {
		Rules []struct {
			Segments      []formatSegment `json:"segments"`
			Distributions []formatShare   `json:"distributions"`
		} `json:"rules"`
		Rollouts []struct {
			Segment *struct {
				Segments []formatSegment `json:"segments"`
			} `json:"segment"`
		} `json:"rollouts"`
	}
	formatSegment struct {
		CreatedAt   json.RawMessage `json:"createdAt"`
		Constraints []struct {
			ID *string `json:"id"`
		} `json:"constraints"`
	}
	formatShare struct {
		VariantID  *string `json:"variantId"`
		VariantKey string  `json:"variantKey"`
		Rollout    float64 `json:"rollout"`
	}
)

// formatVersion recognizes the version from the format of a snapshot: Flipt 2 has a digest, Flipt 1 has more ids and
// repeats the shares. It is empty when nothing says it, which is also the case of a document written by hand.
func formatVersion(raw []byte) string {
	var doc formatSnapshot
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	if doc.Digest != nil {
		return "2"
	}
	first := func(list []formatSegment) bool {
		return slices.ContainsFunc(list, func(s formatSegment) bool {
			return s.CreatedAt != nil || slices.ContainsFunc(s.Constraints, func(c struct {
				ID *string `json:"id"`
			}) bool {
				return c.ID != nil
			})
		})
	}
	for _, f := range doc.Flags {
		for _, r := range f.Rules {
			if first(r.Segments) || slices.ContainsFunc(r.Distributions, func(d formatShare) bool {
				return d.VariantID != nil
			}) {
				return "1"
			}
			shares := make([]share, len(r.Distributions))
			for i, d := range r.Distributions {
				shares[i] = share{d.VariantKey, d.Rollout}
			}
			if repeated(shares, len(r.Segments)) {
				return "1"
			}
		}
		for _, r := range f.Rollouts {
			if r.Segment != nil && first(r.Segment.Segments) {
				return "1"
			}
		}
	}
	return ""
}

// checkVersion says what depends on a version that is not known.
func (im *importer) checkVersion(known bool) {
	if known {
		return
	}
	file := im.file
	var shares, disabled, values, reversed []string
	for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
		f := file.Flags[key]
		if isBoolean(f) {
			if len(f.Targeting) == 0 && f.DefaultRule.Variation != nil && *f.DefaultRule.Variation == variationOff {
				disabled = append(disabled, key)
			}
			continue
		}
		if slices.ContainsFunc(f.Targeting, func(r flagfile.Rule) bool {
			return r.Split != nil && !slices.Equal(newShares(r.Split.Buckets, secondLimits).limits,
				newShares(r.Split.Buckets, serverLimits).limits)
		}) {
			shares = append(shares, key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(file.Segments)) {
		list, _, err := constraints(file.Segments[key])
		if err != nil {
			continue
		}
		if slices.ContainsFunc(list, readsValue) {
			values = append(values, key)
		}
		if slices.ContainsFunc(list, func(c flagfile.Condition) bool { return c.Op == typeNumber+"."+opNotOneOf }) {
			reversed = append(reversed, key)
		}
	}
	var changes []string
	add := func(what string, list []string) {
		if len(list) > 0 {
			more := ""
			if len(list) > maxNamed {
				list, more = list[:maxNamed], fmt.Sprintf(" and %d more", len(list)-maxNamed)
			}
			changes = append(changes, what+" ("+strings.Join(list, ", ")+more+")")
		}
	}
	if file.Source.Version == "" {
		add("shares that do not add up to 100%", shares)
		add("the reason of a disabled boolean flag", disabled)
	}
	if file.Source.Version != "2" {
		add("numbers, dates and booleans that cannot be read", values)
		add("isnotoneof on numbers", reversed)
	}
	if len(changes) == 0 {
		return
	}
	followed := cmp.Or(file.Source.Version, "2")
	im.warn("", "", fmt.Sprintf("the version of the Flipt server is not known, the answers are those of the last Flipt "+
		"%s. The evaluation API changed with the versions for: %s. Import again with the version of your server, or write "+
		"it in source.version. The SDKs that evaluate locally do not depend on it", followed, strings.Join(changes, "; ")))
}

// maxNamed bounds the names written in a warning.
const maxNamed = 5

// readsValue tells if a constraint reads a value that can be invalid.
func readsValue(c flagfile.Condition) bool {
	kind, operator, _ := strings.Cut(c.Op, ".")
	return (kind == typeNumber || kind == typeBool || kind == typeDatetime) && operator != opPresent &&
		operator != opNotPresent
}

// extraRepeat is in the "extra" map of a split: how many times the SDKs that evaluate locally get its buckets. The
// snapshots of Flipt 1 repeat them for each segment of the rule, while its evaluation API uses them once.
const extraRepeat = "repeat"

func repeatOf(s *flagfile.Split) (int, error) {
	v, ok := s.Extra[extraRepeat]
	if !ok {
		return 1, nil
	}
	n, ok := v.(int)
	if f, isFloat := v.(float64); isFloat {
		n, ok = int(f), f == float64(int(f))
	}
	if !ok || n < 1 || n > maxRepeat {
		return 0, errors.New("extra.repeat must be a whole number, at least 1")
	}
	return n, nil
}

// maxRepeat bounds the size of a rule.
const maxRepeat = 1000

// share is a bucket that can be compared.
type share struct {
	variant string  //nolint:unused // compared with ==
	weight  float64 //nolint:unused // compared with ==
}

// repeated tells if a list is the same part written n times.
func repeated[T comparable](list []T, n int) bool {
	if n < 2 || len(list) == 0 || len(list)%n != 0 {
		return false
	}
	size := len(list) / n
	for i := size; i < len(list); i++ {
		if list[i] != list[i-size] {
			return false
		}
	}
	return true
}

// plainJSON writes an attachment like the evaluation API of Flipt 2: no character is escaped without need, and the
// numbers have 64 bits. In its snapshots, only the attachments of the shares are already written so.
func plainJSON(text string) string {
	if !strings.ContainsAny(text, "\\0123456789") {
		return text
	}
	var v any
	if json.Unmarshal([]byte(text), &v) != nil {
		return text
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return text
	}
	return separators.Replace(strings.TrimSuffix(out.String(), "\n"))
}

// separators undoes what encoding/json always escapes. A backslash before one stays with its own pair.
var separators = strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029") //nolint:gochecknoglobals
