package unleash_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

// TestAddresses compares all pairs of a user address and a range, IPv4 addresses written as IPv6 ones included, with
// the Go SDK, and with Node.js and Yggdrasil when they are given.
func TestAddresses(t *testing.T) {
	vendors.Register(unleash.Vendor{})
	addresses := []string{
		"", "10.0.0.1", "10.0.0.2", "11.0.0.1", "::ffff:10.0.0.1", "::ffff:a00:1", "::FFFF:10.0.0.1", "::ffff:11.0.0.1",
		"::10.0.0.1", "::1", "2001:db8::1", "2001:DB8::1", "2001:db8:0::1", "bad", "010.0.0.1", "10.0.0.1:80",
	}
	ranges := []string{
		"10.0.0.0/8", "10.0.0.1/8", "10.0.0.1", "10.0.0.1/32", "0.0.0.0/0", "::/0", "::ffff:10.0.0.1", "::ffff:a00:1",
		"::ffff:10.0.0.0/104", "::ffff:10.0.0.1/8", "::ffff:0:0/96", "2001:db8::/32", "2001:db8::1", "bad", "10.0.0.1/33",
	}
	q := &question{Flags: [][]string{{}}, Users: [][]object{{}}}
	features := []object{}
	add := func(name string, strategy object) {
		features = append(features, object{"name": name, "enabled": true, "strategies": []object{strategy}})
		q.Flags[0] = append(q.Flags[0], name)
	}
	for i, v := range ranges {
		add(fmt.Sprintf("strategy %d", i), object{"name": "remoteAddress", "parameters": object{"IPs": v}})
		add(fmt.Sprintf("constraint %d", i), object{"name": "default", "parameters": object{}, "constraints": []object{
			{"contextName": "remoteAddress", "operator": "IN_CIDR", "values": []string{v}}}})
	}
	for _, a := range addresses {
		q.Users[0] = append(q.Users[0], object{"userId": "u", "remoteAddress": a})
	}
	raw, err := json.Marshal(object{"version": 2, "features": features, "segments": []any{}})
	require.NoError(t, err)
	file, _, err := unleash.Vendor{}.Import(raw)
	require.NoError(t, err)
	e, err := vendors.NewEngine(file)
	require.NoError(t, err)
	ours := func(flag string, u object) bool { return e.Evaluate(flag, u).Variation != "disabled" }
	q.Documents = []string{string(raw)}

	official, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	defer official.Close()
	skipper, ok := official.(prove.Skipper)
	require.True(t, ok)
	compared, skipped := 0, 0
	for u, user := range q.Users[0] {
		for i, flag := range q.Flags[0] {
			if why, _ := skipper.Skip(flag, user); why != "" {
				skipped++
				continue
			}
			compared++
			got := reference.Reference{}.Normalize(file, flag, e.Evaluate(flag, user))
			assert.Equal(t, official.Evaluate(flag, user), got, "Go: %s, %q in %q", flag, addresses[u], ranges[i/2])
		}
	}
	t.Logf("Go: %d compared, %d skipped", compared, skipped)

	sdks := map[string]func(*question) []sdkAnswers{}
	if p := os.Getenv(nodeEnv); p != "" {
		sdks["node"] = startSDK(t, "node", "testdata/sdk.cjs", p)
	}
	if p := os.Getenv(pythonEnv); p != "" {
		sdks["yggdrasil"] = startSDK(t, "python3", "-I", "testdata/sdk.py", p)
	}
	for name, ask := range sdks {
		a := ask(q)[0]
		require.Empty(t, a.Error)
		same, known := 0, 0
		for u, answers := range a.Answers {
			for f, answer := range answers {
				flag, v := q.Flags[0][f], ranges[f/2]
				fields, ok := answer.(object)
				require.True(t, ok, answer)
				if ours(flag, q.Users[0][u]) == fields["enabled"] {
					same++
					continue
				}
				known++
				// The strategy of Node.js only reads IPv4 addresses, and accepts any text equal to the one of the user.
				// For Yggdrasil only, ::/0 has the IPv4 addresses written as IPv6 ones.
				allowed := strings.Contains(v, ":") || v == "bad" && addresses[u] == v
				if name != "node" {
					allowed = strings.HasPrefix(strings.ToLower(addresses[u]), "::ffff:") && (v == "::/0" || v == "::ffff:10.0.0.1/8")
				}
				assert.True(t, allowed && strings.HasPrefix(flag, "strategy"), "%s: %s, %q in %q", name, flag, addresses[u], v)
			}
		}
		t.Logf("%s: %d identical, %d known differences", name, same, known)
	}
}
