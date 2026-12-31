package unleash_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

// valueCase is a constraint, alone in its strategy, and the values of the users.
type valueCase struct {
	op, field, value string
	values, users    []string
	fold             bool
}

// oddValues returns the usual and unusual ways to write a value, and random mixes of their parts.
func oddValues(r *rand.Rand, random int) (numbers, dates, versions, addresses, texts []string) {
	list := func(s string) []string { return strings.Split(s, "|") }
	one := func(s string) string {
		all := list(s)
		return all[r.IntN(len(all))]
	}
	numbers = list("12|11|13|012|+13|-13|13.|.5|-.5|+.5|1e3|1E3|1e+3|1e-3|1e400|-1e400|1e9999999999|-1e9999999999|1e-400|0x10|0X10|0b11|0o17|" +
		"0x1p5|1p5|1_3|1_000|Infinity|-Infinity|+Infinity|infinity|INFINITY|-infinity|Inf|-Inf|+Inf|inf|" +
		"-inf|+inf|INF|NaN|nan|-0|0| 13|13 |\t13|13\n| 11|11 | |abc|13abc|1,3|12.0|12.00000000000000001|" +
		"12.0000000000000000000001|1 3|+-13|--13|+ 13|1e|e3|.|-|+|1.2.3|13f|13n|true|null|١٣|\u00a013|" +
		"99999999999999999999|1e+400|0e0|-0x10|00|1__3|_13|13_||0.10000000000000001")
	for _, year := range []string{"2031", "2021"} {
		for _, rest := range list("T00:00:00Z| 00:00:00Z|t00:00:00z|T00:00:00z|t00:00:00Z| 00:00:00z||T00:00:00|T00:00Z|T00:00|" +
			" 00:00:00|T00:00:00.5Z|T00:00:00,5Z|T00:00:00.123456789012Z|T00:00:00.Z|T00:00:00+02:00|" +
			"T00:00:00+0200|T00:00:00+02|T00:00:00 +02:00| 00:00:00 +0200| 00:00:00 +02:00| 00:00:00 UTC|" +
			"T00:00:00 Z| 00:00:00 Z|T00:00:00UTC|T00:00:00utc|T00:00:00-00:00|T24:00:00Z|T23:59:60Z|" +
			"T25:00:00Z|T00:00:00Z |  00:00:00Z|T1:02:03Z|T00:00:00+24:00|T00:00:00+23:59|T00:00:00+00:60|" +
			"T00:00:00.5+02:00|Tx| x|T 00:00:00Z|T00: 00:00Z|T00:00:00+2:00|T00:00:00\u221202:00") {
			dates = append(dates, year+"-05-06"+rest)
		}
		dates = append(dates, " "+year+"-05-06T00:00:00Z", year+"/05/06", year, year+"-05", year+"-02-30T00:00:00Z")
	}
	dates = append(dates, "", " ", "yesterday", "10000-01-01T00:00:00Z", "+010000-01-01T00:00:00Z", "0000-01-01T00:00:00Z")
	versions = list("1.2.3|1.2.4|1.2.2|v1.2.4|V1.2.4|=1.2.4|= 1.2.4| 1.2.4|1.2.4 | v1.2.4|v 1.2.4|1.2|1|01.2.4|" +
		"1.02.4|1.2.04|1.2.4-alpha|1.2.4-alpha.01|1.2.3-alpha|1.2.4-|1.2.4+|1.2.4+build.01|1.2.3+x|" +
		"1.2.3-0+x|1.2.4.5|1.2.x|1.2.4alpha|1.2.4_1|-1.2.4|1.2.99999999999999999999|1.2.9007199254740993|" +
		"1.2.4-99999999999999999999|1.2.4-é|abc||1.2.4\n|vv1.2.4|==1.2.4|1.2.4- a|1. 2.4|1.2.4-a b|" +
		"1.2.18446744073709551615|1.2.4-a..b|1.2.3-1|1.2.3--|0.0.0")
	addresses = list("10.1.2.3|10.1.2.3 | 10.1.2.3|\t10.1.2.3|10.1.2.3\n|10.1.2.3/32|10.1.2.3/8|10.0.0.0/8|" +
		"10.1.2.3/33|10.1.2|10.1|10|10.01.2.3|010.1.2.3|0x0a.1.2.3|167838211|10.1.2.3:80|11.1.2.3|" +
		"::ffff:10.1.2.3|2001:db8::1|2001:db8::1 | 2001:db8::1|2001:DB8::1|2001:db8::1/64|" +
		"2001:db8::1%eth0|[2001:db8::1]|2001:db8:0:0:0:0:0:1|2001:0db8::0001|10.1.2.256|bad||10.1.2.3.4|" +
		"10.1.2.3a|::|::/0|0.0.0.0")
	texts = make([]string, 0, 16+random)
	texts = append(texts, "", " ", "FR", " FR", "FR ", "fr", "xFRx", "É", "é", "İ", "ß", "ẞ", "K", "ſ", "a\nFR", "\x00")
	for range random {
		space := func() string { return one("|||||||||||||| |  ") }
		dates = append(dates, one("2031|2021|2024")+"-"+one("05|12|02|04")+"-"+one("06|28|30|31")+one("T|T|t| |")+
			one("00|10|23|24")+":"+one("00|59|60")+one(":00|:00|:59|:60|")+one("|||.5|.123|.123456789|,5")+
			one("Z|Z|z| Z|UTC| UTC|+02:00|-02:00|+0200| +02:00| -0200|+24:00|+02:60|"))
		numbers = append(numbers, space()+one("||+|-")+one("12|13|0|012|.|1.|.1|12.0|1_2|Infinity|infinity|Inf|NaN|0xf|0b1|"+
			"0o8|12.00000000000000000001|11.99999999999999999|123456789012345678901234567890|")+
			one("|||||e1|E1|e+1|e-1|e|p1|e400|e-400|f|n")+space())
		versions = append(versions, space()+one("||||v|=")+one("1.2|1.2|01.2|1|1. 2|0.9|2.0")+
			one(".3|.4|.2|.03||.x|.9007199254740992")+one("||||-alpha|-beta|-beta.1|-rc.01|-1|-|-a_b|--")+
			one("||||+a|+|+01|+a_b")+space())
		addresses = append(addresses, space()+one("10.1.2.3|10.255.255.255|11.0.0.0|010.1.2.3|10.1.2|2001:db8::1|2001:DB9::|"+
			"::ffff:10.1.2.3|::ffff:a01:203|::10.1.2.3|::1|::|1::2::3|10.1.2.+3")+one("||||||%eth0|:80|.|/8")+space())
		texts = append(texts, one("|F|a|É|İ|Σ|ΑΣ|aΣ |.Σ")+one("FR|fr|é|É|İ|i|ß|ẞ|K|ſ|s|Σ|ς|ΑΣ|ΑΣΣ|Σ.|A.Σ|A\u0301Σ|1Σ")+
			one("| |a|.|É|x|\u0301|Σ|-"))
	}
	return numbers, dates, versions, addresses, texts
}

func valueCases() []valueCase {
	numbers, dates, versions, addresses, texts := oddValues(
		rand.New(rand.NewPCG(uint64(number("MIGRATION_FIRST", 0)), 3)), number("MIGRATION_VALUES", 100))
	var all []valueCase
	add := func(op, field, value string, users []string) {
		all = append(all, valueCase{op: op, field: field, value: value, users: users})
	}
	for _, order := range []string{"EQ", "LT", "LTE", "GT", "GTE"} {
		for _, v := range []string{"12", "0", "-3.5", "0.1"} {
			add("NUM_"+order, "age", v, numbers)
		}
		for _, v := range []string{"1.2.3", "1.2.3-beta"} {
			add("SEMVER_"+order, "version", v, versions)
		}
	}
	for _, field := range []string{"currentTime", "birth"} {
		add("DATE_BEFORE", field, "2026-01-01T00:00:00Z", dates)
		add("DATE_AFTER", field, "2026-01-01T00:00:00Z", dates)
	}
	for _, v := range []string{"10.0.0.0/8", "10.1.2.3", "2001:db8::/32", "0.0.0.0/0", "::/0", "10.1.2.3/8", "bad"} {
		add("strategy", "remoteAddress", v, addresses)
		for _, field := range []string{"remoteAddress", "ip"} {
			all = append(all, valueCase{op: "IN_CIDR", field: field, values: []string{v}, users: addresses})
		}
	}
	for _, fold := range []bool{false, true} {
		for _, op := range []string{"IN", "NOT_IN", "STR_CONTAINS", "STR_STARTS_WITH", "STR_ENDS_WITH"} {
			for _, v := range []string{"FR", "é", "É", "İ", "i", "ß", "k", "s", "σ", "ς", "ΑΣ", "i\u0307"} {
				all = append(all, valueCase{op: op, field: "country", values: []string{v}, users: texts, fold: fold})
			}
		}
		for _, v := range []string{"FR", "^FR$", ".", "^$", "é", "[a-z]+", `\w`, "k", "s", "a.F", "(?m)^FR$"} {
			all = append(all, valueCase{op: "REGEX", field: "country", value: v, users: texts, fold: fold})
		}
	}
	return all
}

// feature has the constraint, inverted or not.
func (c *valueCase) feature(inverted bool) object {
	strategy := object{"name": "remoteAddress", "parameters": object{"IPs": c.value}}
	if c.op != "strategy" {
		strategy = object{"name": "default", "parameters": object{}, "constraints": []object{{
			"contextName": c.field, "operator": c.op, "inverted": inverted, "caseInsensitive": c.fold,
			"value": c.value, "values": append([]string{}, c.values...),
		}}}
	}
	return object{"name": fmt.Sprint(inverted), "enabled": true, "strategies": []object{strategy}}
}

func (c *valueCase) user(value string) object {
	if c.field == "currentTime" || c.field == "remoteAddress" {
		return object{"userId": "u", c.field: value}
	}
	return object{"userId": "u", "properties": object{c.field: value}}
}

// sdkOnly tells if the Go SDK does not know the operator: the two others decide, and they do not always agree.
func (c *valueCase) sdkOnly() bool {
	return slices.Contains([]string{"IN_CIDR", "REGEX", "SEMVER_GTE", "SEMVER_LTE"}, c.op)
}

// usualDate has the dates of the standard, and the ones close to it. Node.js reads many others.
var usualDate = regexp.MustCompile(
	`^(\d{4}-\d\d(-\d\d([Tt ]\d\d:\d\d(:\d\d(\.\d+)?)?( ?([Zz]|UTC|[+-]\d\d:?\d\d))?)?)?)?$`)

// TestValues reads values written in unusual ways. The service must answer like two of the three SDKs at least. With
// the Go SDK only, the values that it reads in its own way are skipped.
func TestValues(t *testing.T) {
	vendors.Register(unleash.Vendor{})
	cases, q := valueCases(), &question{}
	for i := range cases {
		c := &cases[i]
		raw, err := json.Marshal(object{
			"version": 2, "features": []object{c.feature(false), c.feature(true)}, "segments": []any{},
		})
		require.NoError(t, err)
		users := make([]object, len(c.users))
		for u, v := range c.users {
			users[u] = c.user(v)
		}
		q.Documents, q.Flags = append(q.Documents, string(raw)), append(q.Flags, []string{"false", "true"})
		q.Users = append(q.Users, users)
	}
	var node, rust []sdkAnswers
	if n, p := os.Getenv(nodeEnv), os.Getenv(pythonEnv); n != "" && p != "" {
		node = startSDK(t, "node", "testdata/sdk.cjs", n)(q)
		rust = startSDK(t, "python3", "-I", "testdata/sdk.py", p)(q)
	}
	compared, skipped, undecided := 0, 0, 0
	for d := range cases {
		c := &cases[d]
		file, _, err := unleash.Vendor{}.Import([]byte(q.Documents[d]))
		require.NoError(t, err)
		e, err := vendors.NewEngine(file)
		require.NoError(t, err)
		official, err := reference.Reference{}.New([]byte(q.Documents[d]))
		require.NoError(t, err)
		skipper, ok := official.(prove.Skipper)
		require.True(t, ok)
		for f, flag := range q.Flags[d] {
			for u, user := range q.Users[d] {
				got := e.Evaluate(flag, user).Variation != "disabled"
				want := official.Evaluate(flag, user).Variation != "disabled"
				if node == nil {
					if why, _ := skipper.Skip(flag, user); why != "" {
						skipped++
						continue
					}
				} else {
					n, r := isOn(t, &node[d], u, f), isOn(t, &rust[d], u, f)
					why, _ := skipper.Skip(flag, user)
					alone := n == r && n != want
					assert.False(t, alone && why == "", "the Go SDK is alone, and not skipped: %+v, %s", c.feature(f > 0), user)
					if c.sdkOnly() && n != r || strings.HasPrefix(c.op, "DATE") && !usualDate.MatchString(c.users[u]) {
						undecided++
						continue
					}
					if n == r {
						want = n
					}
				}
				compared++
				assert.Equal(t, want, got, "%+v, user %s", c.feature(f > 0), user)
			}
		}
		official.Close()
		if t.Failed() {
			return
		}
	}
	t.Logf("%d compared, %d skipped, %d undecided", compared, skipped, undecided)
	assert.Greater(t, compared, skipped)
}

func isOn(t *testing.T, a *sdkAnswers, user, flag int) bool {
	t.Helper()
	require.Empty(t, a.Error)
	answer, ok := a.Answers[user][flag].(object)
	require.True(t, ok)
	return answer["enabled"] == true
}
