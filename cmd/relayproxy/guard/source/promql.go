package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// roleLabel tells apart the selectors that are merged in one query.
	roleLabel     = "__goff_role"
	timestampRole = "_ts"
	nameLabel     = "__name__"
	// maxResponse bounds the memory used by the answer of Prometheus.
	maxResponse = 64 << 20
)

// point is the last sample of a series.
type point struct {
	role   string
	labels map[string]string
	at     float64
	value  float64
}

// selection is a selector and the role it plays in a metric.
type selection struct{ role, selector string }

// buildQuery reads the last sample of every selector, with its real timestamp.
//
// It has to be one query: a query sees one consistent state of the database and a scrape is stored at once, so the
// selectors come from the same scrapes. Two queries could see a new scrape for the failures but not for the total.
func buildQuery(selections []selection) string {
	parts := make([]string, 0, 2*len(selections))
	for _, s := range selections {
		parts = append(parts,
			fmt.Sprintf("label_replace(%s\n,%q,%q,\"\",\"\")", s.selector, roleLabel, s.role),
			fmt.Sprintf("label_replace(timestamp(%s\n),%q,%q,\"\",\"\")", s.selector, roleLabel, s.role+timestampRole))
	}
	return strings.Join(parts, " or ")
}

type promResponse struct {
	Status string `json:"status"`
	Error  string `json:"error"`
	Data   struct {
		ResultType string       `json:"resultType"`
		Result     []promSeries `json:"result"`
	} `json:"data"`
}

type promSeries struct {
	Metric    map[string]string `json:"metric"`
	Value     []any             `json:"value"`
	Histogram json.RawMessage   `json:"histogram"`
}

type promClient struct {
	endpoint string
	headers  map[string]string
	http     *http.Client
}

func newPromClient(rawURL string, headers map[string]string) (*promClient, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid Prometheus URL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid Prometheus URL %q: an http or https URL is expected", u.Redacted())
	}
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, MaxIdleConnsPerHost: 16,
		IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true}
	return &promClient{endpoint: u.JoinPath("api/v1/query").String(), headers: headers,
		http: &http.Client{Transport: transport}}, nil
}

func (c *promClient) query(ctx context.Context, query string) ([]point, error) {
	body := url.Values{"query": {query}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range c.headers {
		req.Header.Set(k, v)
		if strings.EqualFold(k, "Host") {
			req.Host = v
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxResponse {
		return nil, errors.New("the answer of Prometheus is too big, select fewer series")
	}
	var out promResponse
	err = json.Unmarshal(content, &out)
	if out.Error != "" {
		return nil, fmt.Errorf("prometheus: %s", out.Error)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("prometheus answered with the status %d", resp.StatusCode)
	}
	if err != nil {
		return nil, fmt.Errorf("invalid answer of Prometheus: %w", err)
	}
	if out.Data.ResultType != "vector" {
		return nil, fmt.Errorf("prometheus returned a %s instead of a vector", out.Data.ResultType)
	}
	return points(out.Data.Result)
}

// points joins the values with their timestamps.
func points(result []promSeries) ([]point, error) {
	values, stamps := make(map[string]point, len(result)/2), make(map[string]float64, len(result)/2)
	for _, s := range result {
		role := s.Metric[roleLabel]
		delete(s.Metric, roleLabel)
		delete(s.Metric, nameLabel) // timestamp() removes it
		if len(s.Histogram) > 0 {
			return nil, errors.New("native histograms are not supported, select the _bucket series")
		}
		v, ok := sampleValue(s.Value)
		if !ok {
			continue
		}
		if original, isStamp := strings.CutSuffix(role, timestampRole); isStamp {
			stamps[seriesKey(original, s.Metric)] = v
			continue
		}
		values[seriesKey(role, s.Metric)] = point{role: role, labels: s.Metric, value: v}
	}
	out := make([]point, 0, len(values))
	for key, p := range values {
		if at, ok := stamps[key]; ok {
			p.at = at
			out = append(out, p)
		}
	}
	return out, nil
}

func sampleValue(v []any) (float64, bool) {
	if len(v) != 2 {
		return 0, false
	}
	s, ok := v[1].(string)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0
}
