package launchdarkly

import (
	stdcontext "context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// cloud answers like the two hosts of an instance of LaunchDarkly, without any network.
type cloud struct {
	domain       string
	environments int
	pageLimit    int
	noTotal      bool
	noOffset     bool
	hiddenKeys   bool
	refuse       int // number of requests answered with 429
	apiCalls     int
}

func (c *cloud) RoundTrip(r *http.Request) (*http.Response, error) {
	answer := func(code int, header http.Header, body string) (*http.Response, error) {
		return &http.Response{
			StatusCode: code, Status: strconv.Itoa(code), Header: header, Request: r,
			Body: io.NopCloser(strings.NewReader(body)),
		}, nil
	}
	if c.refuse > 0 {
		c.refuse--
		return answer(429, http.Header{"X-Ratelimit-Reset": {"1"}}, "")
	}
	switch r.URL.Scheme + "://" + r.URL.Host + r.URL.Path {
	case "https://sdk." + c.domain + "/sdk/latest-all":
		return answer(200, nil, `{"flags":{},"key":"`+r.Header.Get("Authorization")+`"}`)
	case "https://app." + c.domain + "/api/v2/projects/shop/environments":
		if r.Header.Get("Authorization") != "api-token" || r.Header.Get("LD-API-Version") != "20240415" {
			return answer(401, nil, "")
		}
		c.apiCalls++
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if c.noOffset {
			offset = 0
		}
		var items []string
		for i := offset; i < min(offset+min(limit, c.pageLimit), c.environments); i++ {
			key := fmt.Sprintf("sdk-%d", i)
			if c.hiddenKeys {
				key = "sdk-****"
			}
			items = append(items, fmt.Sprintf(`{"key":"env-%d","apiKey":"%s","mobileKey":"mob-%d","_id":"id"}`, i, key, i))
		}
		total := fmt.Sprintf(`"totalCount":%d,`, c.environments)
		if c.noTotal {
			total = ""
		}
		return answer(200, nil, `{`+total+`"items":[`+strings.Join(items, ",")+`]}`)
	}
	return answer(404, nil, "")
}

func TestFetchProject(t *testing.T) {
	tests := []struct {
		name, url string
		cloud     cloud
		calls     int
		wantErr   string
	}{
		{"one page", "", cloud{domain: "launchdarkly.com", environments: 3, pageLimit: 100}, 1, ""},
		{"no environment", "", cloud{domain: "launchdarkly.com", pageLimit: 100}, 1, ""},
		{"many pages", "", cloud{domain: "launchdarkly.com", environments: 120, pageLimit: 100}, 3, ""},
		{"smaller pages than asked", "", cloud{domain: "launchdarkly.com", environments: 45, pageLimit: 20}, 3, ""},
		{"no total", "", cloud{domain: "launchdarkly.com", environments: 45, pageLimit: 20, noTotal: true}, 4, ""},
		{
			"always the same page", "",
			cloud{domain: "launchdarkly.com", environments: 5, pageLimit: 5, noTotal: true, noOffset: true}, 2, "",
		},
		{
			"Europe", "https://app.eu.launchdarkly.com/",
			cloud{domain: "eu.launchdarkly.com", environments: 3, pageLimit: 100}, 1, "",
		},
		{
			"federal", "https://app.launchdarkly.us",
			cloud{domain: "launchdarkly.us", environments: 3, pageLimit: 100}, 1, "",
		},
		{
			"URL of the SDKs", "https://sdk.launchdarkly.us",
			cloud{domain: "launchdarkly.us", environments: 3, pageLimit: 100}, 1, "",
		},
		{"too many requests", "", cloud{domain: "launchdarkly.com", environments: 3, pageLimit: 100, refuse: 2}, 1, ""},
		{"always too many requests", "", cloud{domain: "launchdarkly.com", refuse: 100}, 0, "429"},
		{
			"keys that the token cannot read", "",
			cloud{domain: "launchdarkly.com", environments: 1, pageLimit: 9, hiddenKeys: true}, 1, "--key",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envs, err := Vendor{}.Fetch(stdcontext.Background(), vendors.FetchOptions{
				URL: tt.url, Token: "api-token", Project: "shop", Client: &http.Client{Transport: &tt.cloud},
			})
			assert.Equal(t, tt.calls, tt.cloud.apiCalls)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Len(t, envs, tt.cloud.environments)
			for i, e := range envs {
				assert.Equal(t, fmt.Sprintf("env-%d", i), e.Name)
				assert.Contains(t, string(e.Raw), fmt.Sprintf(`"sdk-%d"`, i))
			}
		})
	}
}

func TestHosts(t *testing.T) {
	api, sdk := hosts("http://localhost:8080/")
	assert.Equal(t, "http://localhost:8080", api)
	assert.Equal(t, "http://localhost:8080", sdk)
}
