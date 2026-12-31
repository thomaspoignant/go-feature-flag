//nolint:goconst,prealloc // generated documents: names read best in place, and null is not an empty list
package unleash

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
)

func pick[T any](r *rand.Rand, list []T) T { return list[r.IntN(len(list))] }

func chance(r *rand.Rand, percent int) bool { return r.IntN(100) < percent }

func randomIP(r *rand.Rand) string {
	if chance(r, 20) {
		return fmt.Sprintf("2001:db8:%x::%x", r.IntN(4), r.IntN(1<<16))
	}
	mapped := ""
	if chance(r, 10) {
		mapped = "::ffff:"
	}
	return fmt.Sprintf("%s%d.%d.%d.%d", mapped, pick(r, []int{10, 192, 172, 8}), pick(r, []int{0, 168, 16}), r.IntN(4),
		r.IntN(256))
}

func randomID(r *rand.Rand) string {
	switch r.IntN(6) {
	case 0:
		return fmt.Sprintf("%08x-%04x-4%03x-a%03x-%012x", r.Uint32(), r.IntN(1<<16), r.IntN(1<<12), r.IntN(1<<12),
			r.Int64N(1<<48))
	case 1:
		return strconv.Itoa(r.IntN(1 << 30))
	case 2:
		return fmt.Sprintf("jané.%d@éxample.com", r.IntN(100000))
	}
	return fmt.Sprintf("user-%d", r.IntN(1000000))
}

// around returns values that match the constraint, and values that almost do.
func (c *constraint) around() []string {
	var out []string
	for _, v := range c.Values {
		out = append(out, v, v, strings.ToUpper(v), strings.ToLower(v), " "+v, v+"x", "x"+v, "x"+v+"y", "")
		if letters := []rune(v); len(letters) > 1 {
			out = append(out, string(letters[1:]), string(letters[:len(letters)-1]))
		}
		if c.Operator == "IN_CIDR" {
			out = append(out, aroundIP(v)...)
		}
	}
	switch kind, _, _ := strings.Cut(c.Operator, "_"); kind {
	case "NUM":
		out = append(out, c.Value, "", "abc", " "+c.Value, c.Value+".0", "0x10", "1e3", "Inf", "-1",
			"Infinity", "-Infinity", "infinity", "12.00000000000000000001")
		if f, err := strconv.ParseFloat(c.Value, 64); err == nil {
			for _, d := range []float64{-100, -1, -0.5, 0.25, 1, 100, 0.0000001} {
				out = append(out, strconv.FormatFloat(f+d, 'f', -1, 64))
			}
		}
	case "DATE":
		out = append(out, c.Value, "", "yesterday", "2024-01-01")
		if t, err := time.Parse(time.RFC3339, c.Value); err == nil {
			for _, d := range []time.Duration{-24 * time.Hour, -time.Second, -time.Millisecond, time.Millisecond, time.Hour} {
				out = append(out, t.Add(d).Format(time.RFC3339Nano))
			}
			out = append(out, t.In(time.FixedZone("", 5*3600)).Format(time.RFC3339))
			after := t.Add(time.Hour).UTC()
			for _, layout := range []string{
				"2006-01-02 15:04:05Z", "2006-01-02t15:04:05z", "2006-01-02T15:04:05+0000", "2006-01-02 15:04:05",
				"2006-01-02T15:04Z", "2006-01-02T15:04:05Z ", "2006-01-02T15:04:05,5Z", "2006-01-02 15:04:05 UTC",
			} {
				out = append(out, after.Format(layout))
			}
		}
	case "SEMVER":
		out = append(out, c.Value, "", "1.2", "v"+c.Value, "01.2.3", c.Value+" ", "="+c.Value,
			c.Value+"+build.5", c.Value+"-rc.1", "banana")
		if v, err := semver.StrictNewVersion(c.Value); err == nil {
			out = append(out, v.IncPatch().String(), v.IncMinor().String(), v.IncMajor().String(), "0.0.1", "99.0.0",
				fmt.Sprintf("%d.%d.%d-alpha.10", v.Major(), v.Minor(), v.Patch()),
				fmt.Sprintf("%d.%d.%d-alpha.9", v.Major(), v.Minor(), v.Patch()))
		}
	case "REGEX":
		out = append(out, regexSamples...)
	}
	return out
}

func aroundIP(v string) []string {
	v = strings.TrimSpace(v)
	ip, network, err := net.ParseCIDR(v)
	if err != nil {
		return []string{v, " " + v}
	}
	first := network.IP
	last, before := make(net.IP, len(first)), make(net.IP, len(first))
	for i := range first {
		last[i], before[i] = first[i]|^network.Mask[i], first[i]
	}
	if ones, bits := network.Mask.Size(); ones > 0 {
		before[(ones-1)/8] ^= 1 << ((bits - ones) % 8)
	}
	return []string{ip.String(), ip.String() + " ", first.String(), last.String(), last.String(), before.String()}
}

// source is where values for users come from: the ones of a strategy, by field.
type source map[string][]string

func (s source) add(field string, values ...string) {
	if len(values) > 0 {
		s[field] = append(s[field], values...)
	}
}

func (d *document) source(st *strategy) source {
	s := source{}
	constraints := st.Constraints
	for _, id := range st.Segments {
		constraints = append(constraints[:len(constraints):len(constraints)], d.segments[id]...)
	}
	for i := range constraints {
		s.add(constraints[i].ContextName, constraints[i].around()...)
	}
	if ids, ok := st.Parameters["userIds"].(string); ok {
		for id := range strings.SplitSeq(ids, ",") {
			s.add("userId", strings.TrimSpace(id), strings.TrimSpace(id), id)
		}
	}
	if ips, ok := st.Parameters["IPs"].(string); ok {
		for ip := range strings.SplitSeq(ips, ",") {
			s.add("remoteAddress", aroundIP(ip)...)
		}
	}
	addVariants(s, st.Variants)
	if stickiness, ok := st.Parameters["stickiness"].(string); ok {
		addSticky(s, stickiness)
	}
	return s
}

func addSticky(s source, field string) {
	if !isDefault(field) && field != "random" {
		s.add(field, "a", "b", "c", "d", "e", "f", "1", "2", "3", "")
	}
}

func addVariants(s source, variants []variant) {
	for _, v := range variants {
		addSticky(s, v.Stickiness)
		for _, o := range v.Overrides {
			s.add(o.ContextName, o.Values...)
		}
	}
}

var regexSamples = []string{ //nolint:gochecknoglobals
	"FR", "fr", "DE", "FRANCE", "user-1", "USER-42", "a@corp.com", "A@CORP.COM", "a@corpXcom", "", "é",
}

// Contexts implements prove.Reference.
//
//nolint:gocognit // one step per part of a user; the order of the draws must not change
func (Reference) Contexts(raw []byte) (func(r *rand.Rand) map[string]any, error) {
	d, err := readDocument(raw)
	if err != nil {
		return nil, err
	}
	all := source{}
	var each []source
	for _, name := range d.names {
		f := d.flags[name]
		own := source{}
		addVariants(own, f.Variants)
		each = append(each, own)
		for i := range f.Strategies {
			each = append(each, d.source(&f.Strategies[i]))
		}
	}
	names := []string{}
	for _, s := range each {
		for k, v := range s {
			if all[k] == nil {
				names = append(names, k)
			}
			all.add(k, v...)
		}
	}
	// The order of a map changes at each run, and a seed must always give the same users.
	slices.Sort(names)
	return func(r *rand.Rand) map[string]any {
		u := map[string]any{}
		if chance(r, 88) {
			u["userId"] = randomID(r)
		}
		if chance(r, 60) {
			u["sessionId"] = "s" + strconv.Itoa(r.IntN(1<<20))
		}
		if chance(r, 60) {
			u["remoteAddress"] = randomIP(r)
		}
		if chance(r, 99) {
			u["appName"] = pick(r, []string{"shop", "backend", "ios"})
		}
		if chance(r, 60) {
			u["environment"] = pick(r, []string{"production", "development"})
		}
		props := map[string]any{}
		for _, k := range names {
			switch {
			case isStandard(k):
				if chance(r, 25) {
					u[k] = pick(r, all[k])
				}
			case chance(r, 80):
				props[k] = pick(r, all[k])
			}
		}
		if len(each) > 0 {
			target := pick(r, each)
			for _, k := range names {
				if values := target[k]; len(values) > 0 && chance(r, 85) {
					if isStandard(k) {
						u[k] = pick(r, values)
					} else {
						props[k] = pick(r, values)
					}
				}
			}
		}
		if len(props) > 0 {
			u["properties"] = props
		}
		return u
	}, nil
}

func isStandard(field string) bool {
	switch field {
	case "userId", "sessionId", "remoteAddress", "environment", "appName", "currentTime":
		return true
	}
	return false
}

// generator writes random environments with every feature of Unleash.
type generator struct {
	r        *rand.Rand
	segments int
}

type object = map[string]any

// RandomEnvironment implements prove.Reference.
func (Reference) RandomEnvironment(r *rand.Rand, flags int) []byte {
	g := &generator{r: r, segments: 1 + r.IntN(6)}
	segments := make([]object, 0, g.segments)
	for i := range g.segments {
		segments = append(segments, object{"id": i + 1, "name": fmt.Sprintf("segment-%d", i+1),
			"constraints": g.constraints(1 + r.IntN(2))})
	}
	features := make([]object, 0, flags)
	// The first flags can be the parents of the others.
	parents := flags / 3
	for i := range flags {
		f := g.flag(fmt.Sprintf("flag-%d", i))
		if i >= parents && parents > 0 && chance(r, 35) {
			f["dependencies"] = g.dependencies(features[:parents], features)
		}
		features = append(features, f)
	}
	data, err := json.Marshal(object{"version": 2, "features": features, "segments": segments,
		"query": object{"environment": "production", "inlineSegmentConstraints": false}})
	if err != nil {
		panic(err) // only maps, slices and texts: it cannot fail
	}
	return data
}

func (g *generator) dependencies(parents, all []object) []object {
	list := []object{}
	for range 1 + g.r.IntN(2) {
		parent := pick(g.r, parents)
		if chance(g.r, 15) {
			parent = pick(g.r, all) // maybe one that has a parent
		}
		d := object{"feature": parent["name"]}
		switch g.r.IntN(5) {
		case 0:
			d["enabled"] = false
		case 1:
			d["enabled"] = true
		case 2, 3:
			d["variants"] = []string{pick(g.r, variantNames), pick(g.r, variantNames)}
		}
		if chance(g.r, 2) {
			d["feature"] = "missing-flag"
		}
		list = append(list, d)
	}
	return list
}

func (g *generator) flag(name string) object {
	f := object{"name": name, "type": "release", "description": "", "project": "default", "stale": false,
		"enabled": chance(g.r, 94), "impressionData": chance(g.r, 20), "variants": []object{}}
	strategies := []object{}
	for range g.r.IntN(4) + g.r.IntN(2) {
		strategies = append(strategies, g.strategy(name))
	}
	f["strategies"] = strategies
	if chance(g.r, 25) {
		f["variants"] = g.variants(g.stickiness(), true)
	}
	return f
}

func (g *generator) stickiness() string {
	switch n := g.r.IntN(100); {
	case n < 60:
		return "default"
	case n < 72:
		return "userId"
	case n < 82:
		return "sessionId"
	case n < 97:
		return pick(g.r, []string{"country", "plan", "company", "remoteAddress", "appName"})
	}
	return "random"
}

func (g *generator) percentage() any {
	switch n := g.r.IntN(100); {
	case n < 10:
		return "0"
	case n < 35:
		return "100"
	case n < 37:
		return pick(g.r, []any{"abc", "", "33.5", "150", "-5", "1e1", 42, "0.5"})
	}
	return strconv.Itoa(1 + g.r.IntN(99))
}

//nolint:funlen // one case per strategy; the order of the draws must not change
func (g *generator) strategy(flag string) object {
	groupID := flag
	if chance(g.r, 20) {
		groupID = pick(g.r, []string{"shared", "", "groupé"})
	}
	stickiness := g.stickiness()
	params, name := object{}, "flexibleRollout"
	switch n := g.r.IntN(100); {
	case n < 55:
		params = object{"rollout": g.percentage(), "stickiness": stickiness, "groupId": groupID}
		if chance(g.r, 5) {
			delete(params, "groupId")
		}
	case n < 65:
		name = "default"
	case n < 73:
		name = "userWithId"
		ids := []string{}
		for range 1 + g.r.IntN(6) {
			ids = append(ids, fmt.Sprintf("user-%d", g.r.IntN(50)))
		}
		params["userIds"] = strings.Join(ids, pick(g.r, []string{",", ", ", " , ", ",,"}))
	case n < 79:
		name = "gradualRolloutUserId"
		params = object{"percentage": g.percentage(), "groupId": groupID}
	case n < 84:
		name = "gradualRolloutSessionId"
		params = object{"percentage": g.percentage(), "groupId": groupID}
	case n < 85:
		name = "gradualRolloutRandom"
		params["percentage"] = g.percentage()
	case n < 92:
		name = "remoteAddress"
		params["IPs"] = strings.Join([]string{pick(g.r, addresses), pick(g.r, addresses)}, pick(g.r, []string{",", ", "}))
	case n < 95:
		name = "applicationHostname"
		host, _ := os.Hostname()
		if env := os.Getenv("HOSTNAME"); env != "" {
			host = env
		}
		params["hostNames"] = pick(g.r, []string{"other", "other," + strings.ToUpper(host), "a,b"})
	default:
		name = "customStrategy"
		params["level"] = "3"
	}
	s := object{"name": name, "parameters": params, "constraints": g.constraints(max(0, g.r.IntN(5)-1)),
		"variants": []object{}}
	if chance(g.r, 30) {
		ids := []int{1 + g.r.IntN(g.segments)}
		if chance(g.r, 30) {
			ids = append(ids, 1+g.r.IntN(g.segments))
		}
		if chance(g.r, 2) {
			ids = append(ids, 99)
		}
		s["segments"] = ids
	}
	if chance(g.r, 35) && (name == "flexibleRollout" || chance(g.r, 30)) {
		s["variants"] = g.variants(stickiness, false)
		if _, ok := params["groupId"]; !ok && name != "flexibleRollout" {
			params["groupId"] = groupID
		}
	}
	return s
}

var variantNames = []string{"control", "blue", "green", "enabled", "disabled", "variant é"} //nolint:gochecknoglobals

func (g *generator) variants(stickiness string, overrides bool) []object {
	names := append([]string{}, variantNames...)
	g.r.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
	names = names[:1+g.r.IntN(4)]
	left, list := 1000, make([]object, 0, len(names))
	if chance(g.r, 1) {
		left = 0
	}
	for i, n := range names {
		w := left
		if i < len(names)-1 && left > 0 {
			w = g.r.IntN(left + 1)
		}
		left -= w
		v := object{"name": n, "weight": w, "weightType": pick(g.r, []string{"variable", "fix"}), "stickiness": stickiness}
		if chance(g.r, 70) {
			v["payload"] = pick(g.r, []object{
				{"type": "string", "value": "v" + strconv.Itoa(g.r.IntN(3))}, {"type": "json", "value": `{"a":[1,"é"]}`},
				{"type": "csv", "value": "a,b"}, {"type": "number", "value": "12"},
			})
		}
		if overrides && chance(g.r, 20) {
			v["overrides"] = []object{pick(g.r, []object{
				{"contextName": "userId", "values": []string{"user-1", "user-2"}},
				{"contextName": "country", "values": []string{"FR"}}, {"contextName": "plan", "values": []string{"pro", "free"}},
				{"contextName": "environment", "values": []string{"production"}}, {"contextName": "plan", "values": []string{}},
			})}
		}
		list = append(list, v)
	}
	return list
}

var addresses = []string{ //nolint:gochecknoglobals
	"10.0.0.0/8", "10.0.1.7", "192.168.1.0/24", "172.16.2.9/30", "2001:db8:1::/48", "2001:db8::1", "bad", "10.0.0.0/33",
	"8.0.0.0/7", "::ffff:10.0.2.1",
}

func (g *generator) constraints(n int) []object {
	list := make([]object, 0, n)
	for range n {
		list = append(list, g.constraint())
	}
	return list
}

func (g *generator) some(pool []string) []string {
	out := []string{}
	for range 1 + g.r.IntN(3) {
		out = append(out, pick(g.r, pool))
	}
	return out
}

func (g *generator) constraint() object {
	c := object{"inverted": chance(g.r, 25), "caseInsensitive": chance(g.r, 30)}
	countries := []string{"FR", "DE", "US", "Éire", "it"}
	set := func(field, op string, values []string, value string) object {
		c["contextName"], c["operator"], c["values"] = field, op, values
		if value != "" || values == nil {
			c["value"] = value
		}
		if values == nil {
			c["values"] = []string{}
		}
		return c
	}
	switch n := g.r.IntN(100); {
	case n < 30:
		op := pick(g.r, []string{"IN", "NOT_IN"})
		switch g.r.IntN(4) {
		case 0:
			return set("plan", op, g.some([]string{"pro", "free", "enterprise"}), "")
		case 1:
			return set(pick(g.r, []string{"environment", "appName"}), op, g.some([]string{"production", "shop", "ios"}), "")
		case 2:
			return set("userId", op, g.some([]string{"user-1", "user-2", "user-3"}), "")
		}
		if chance(g.r, 2) {
			return set("country", op, []string{"", "FR"}, "")
		}
		return set("country", op, g.some(countries), "")
	case n < 50:
		op := pick(g.r, []string{"STR_CONTAINS", "STR_STARTS_WITH", "STR_ENDS_WITH"})
		if chance(g.r, 50) {
			return set("country", op, g.some(countries), "")
		}
		return set("userId", op, g.some([]string{"user", "1", "É", "corp.com", "7"}), "")
	case n < 67:
		op := pick(g.r, []string{"NUM_EQ", "NUM_LT", "NUM_LTE", "NUM_GT", "NUM_GTE"})
		if chance(g.r, 2) {
			return set("age", op, nil, "eighteen")
		}
		return set("age", op, nil, pick(g.r, []string{"18", "0", "-3.5", "0.1", "9007199254740993", "1e2"}))
	case n < 78:
		op := pick(g.r, []string{"DATE_AFTER", "DATE_BEFORE"})
		return set("currentTime", op, nil, pick(g.r, []string{
			"2024-02-29T12:00:00.000Z", "2099-01-01T00:00:00.000Z", "2025-06-01T08:30:00+02:00",
		}))
	case n < 90:
		op := pick(g.r, []string{"SEMVER_EQ", "SEMVER_GT", "SEMVER_LT"})
		if chance(g.r, 2) {
			return set("version", op, nil, "v1.2.3")
		}
		return set("version", op, nil, pick(g.r, []string{"1.2.3", "2.0.0-beta.2", "10.0.0"}))
	case n < 91:
		return set("version", pick(g.r, []string{"SEMVER_GTE", "SEMVER_LTE"}), nil, "1.2.3")
	case n < 92:
		return set("remoteAddress", "IN_CIDR", g.some(addresses), "")
	case n < 93:
		return set(pick(g.r, []string{"country", "userId"}), "REGEX", nil,
			pick(g.r, []string{"^FR$", "(?i)user-\\d+", "@corp\\.com$", "("}))
	case n < 94:
		return set("country", "UNKNOWN_OPERATOR", []string{"FR"}, "")
	}
	return set("company", pick(g.r, []string{"IN", "NOT_IN"}), g.some([]string{"acme", "globex"}), "")
}
