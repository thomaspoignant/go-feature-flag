// Package growthbook lets GrowthBook SDKs talk to this service. The format of the payload, the conditions and the
// bucketing follow the public documentation and the open source SDKs; nothing here depends on GrowthBook packages.
//
// What the Go SDK does not read, but another one does, is kept in the flag file and sent back: every SDK gets the same
// answers as with GrowthBook. This service itself answers like the Go SDK. The JS SDK is different on these points,
// whatever server it uses:
//   - a regex uses the syntax of the language. Look-around, back references and more than 1000 repeats only work in JS;
//     "(?i)", "\pL" or "\p{L}", "\z" and "[]a]" only in Go. "\u0061" is an "a" in JS and an error in Go, "\s" matches
//     more spaces in JS, and "." matches neither "\r" nor the whole of an emoji;
//   - the version operators read a number with an exponent (1e21) in another way, and compare the versions with an
//     emoji in the order of UTF-16;
//   - "$ini", "$nini" and "$alli" compare with toLowerCase, the Go SDK uses the Unicode case folding ("ſ" is "s");
//   - an object is compared with its keys in the same order, the Go SDK ignores the order;
//   - numbers of more than 21 digits, or very small, are hashed with an exponent, the Go SDK writes every digit;
//   - when evaluating a malformed part of a condition is an error, JS and Go do not find it at the same moment;
//   - with a coverage of null or an empty list of ranges, JS includes nobody, the Go SDK ignores them; with an empty
//     list of filters, JS ignores the namespace; without seed, JS filters use the text "undefined";
//   - negative weights whose sum is 1 are used by JS, the Go SDK uses equal weights;
//   - a list of "meta" shorter than the variations is an error in JS;
//   - JS only reads the exact names of the fields, the Go SDK reads "Force" like "force";
//   - when the weights of a contextual bandit do not suit the experiment, JS uses equal weights, the Go SDK uses the
//     weights of the experiment;
//   - the option defaultHashVersion of the JS SDK still applies to the rules without version.
//
// What depends on the application stays in the SDK, and works as before: sticky buckets, forced variations and
// features, QA mode, variation forced by the query string, remote saved groups, tracking callbacks. This service has
// no memory of the users: evaluated here (OpenFeature), an experiment ignores the sticky buckets.
package growthbook

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Name of the vendor in configurations and flag files.
const Name = "growthbook"

// Vendor implements vendors.Vendor.
type Vendor struct{}

var (
	_ vendors.Vendor     = Vendor{}
	_ vendors.KeyChecker = Vendor{}
)

// Name implements vendors.Vendor.
func (Vendor) Name() string { return Name }

// Dialect implements vendors.Vendor.
func (Vendor) Dialect() engine.Dialect { return newDialect() }

// CheckDecryptionKey implements vendors.KeyChecker.
func (Vendor) CheckDecryptionKey(key string) error {
	_, err := newCipher(key)
	return err
}

// FromOpenFeature converts an OpenFeature context the way the GrowthBook provider of OpenFeature does.
func (Vendor) FromOpenFeature(ctx map[string]any) map[string]any {
	key, ok := ctx["targetingKey"]
	if _, hasID := ctx["id"]; !ok || hasID {
		return ctx
	}
	out := make(map[string]any, len(ctx)+1)
	for k, v := range ctx {
		out[k] = v
	}
	out["id"] = key
	return out
}

const (
	defaultAPI = "https://api.growthbook.io"
	defaultCDN = "https://cdn.growthbook.io"
	// maxDocument bounds what is read from GrowthBook.
	maxDocument = 256 << 20
	// maxPages bounds the list of SDK connections.
	maxPages = 100
)

// Fetch implements vendors.Vendor. It needs the client key of an SDK connection per environment, as
// "name=sdk-abc" or "name=sdk-abc:decryptionKey", or a secret API key: the SDK connections are then listed.
func (Vendor) Fetch(ctx context.Context, o vendors.FetchOptions) ([]vendors.Environment, error) {
	if o.Client == nil {
		o.Client = &http.Client{Timeout: time.Minute}
	}
	host := strings.TrimSuffix(o.URL, "/")
	list := make([]connection, 0, len(o.Keys))
	for i, k := range o.Keys {
		name, key, ok := strings.Cut(k, "=")
		// A decryption key ends with "=".
		if !ok || strings.Contains(name, ":") {
			name, key = fmt.Sprintf("environment-%d", i+1), k
		}
		key, secret, _ := strings.Cut(key, ":")
		list = append(list, connection{Name: name, Key: key, Secret: secret, Encrypted: secret != "", Project: o.Project})
	}
	if len(list) == 0 {
		if o.Token == "" {
			return nil, errors.New("give the client key of each SDK connection, or a secret API key to list them")
		}
		var err error
		if list, err = connections(ctx, o, host); err != nil {
			return nil, err
		}
	}
	if host == "" {
		host = defaultCDN
	}
	out := make([]vendors.Environment, 0, len(list))
	for _, c := range list {
		raw, err := get(ctx, o.Client, host+pathFeatures+url.PathEscape(c.Key), "")
		if err == nil && c.Encrypted {
			raw, err = decryptPayload(raw, c.Secret)
		}
		if err != nil {
			return nil, fmt.Errorf("SDK connection %q: %w", c.Name, err)
		}
		out = append(out, vendors.Environment{Project: c.Project, Name: c.Name, Raw: raw})
	}
	return out, nil
}

// connection is an SDK connection: an environment, and the projects it contains.
type connection struct {
	Name        string `json:"name"`
	Key         string `json:"key"`
	Environment string `json:"environment"`
	Project     string `json:"project"`
	Encrypted   bool   `json:"encryptPayload"`
	Secret      string `json:"encryptionKey"`
}

func connections(ctx context.Context, o vendors.FetchOptions, host string) ([]connection, error) {
	if host == "" {
		host = defaultAPI
	}
	var out []connection
	offset := 0
	for range maxPages {
		q := url.Values{"limit": {"100"}, "offset": {fmt.Sprint(offset)}}
		if o.Project != "" {
			q.Set("projectId", o.Project)
		}
		raw, err := get(ctx, o.Client, host+"/api/v1/sdk-connections?"+q.Encode(), o.Token)
		if err != nil {
			return nil, fmt.Errorf("list of SDK connections: %w", err)
		}
		var page struct {
			Connections []connection `json:"sdkConnections"`
			HasMore     bool         `json:"hasMore"`
			Next        int          `json:"nextOffset"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("list of SDK connections: %w", err)
		}
		out = append(out, page.Connections...)
		if !page.HasMore || page.Next <= offset {
			return out, nil
		}
		offset = page.Next
	}
	return nil, errors.New("too many SDK connections: give the client keys instead")
}

// get never puts the URL in its errors: it contains the client key.
func get(ctx context.Context, client *http.Client, u, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, errors.New("invalid URL")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GrowthBook answered %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	if err == nil && len(raw) > maxDocument {
		err = errors.New("the document is too large")
	}
	return raw, err
}

// encryptedSections gives the plain name of each encrypted section of the payload.
var encryptedSections = map[string]string{ //nolint:gochecknoglobals
	"encryptedFeatures": "features", "encryptedSavedGroups": "savedGroups", "encryptedExperiments": "experiments",
	"encryptedContextualBandits": "contextualBandits", "encryptedInterleavings": "interleavings",
}

// decryptPayload writes the encrypted sections in clear, and empties the encrypted ones: they are "", or null when the
// document had no plain section with the same content.
func decryptPayload(raw []byte, key string) ([]byte, error) {
	list, err := vendors.Fields(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid document: %w", err)
	}
	for i, s := range slices.Clone(list) {
		name := encryptedSections[s.Name]
		encrypted, _ := decode(s.Text).(string)
		if name == "" || encrypted == "" {
			continue
		}
		plain, err := decrypt(encrypted, key)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		if !json.Valid(plain) {
			return nil, fmt.Errorf("%s: wrong decryption key", s.Name)
		}
		if j := slices.IndexFunc(list, func(o vendors.Field) bool { return o.Name == name }); j >= 0 {
			list[i].Text, list[j].Text = json.RawMessage(`""`), plain
			continue
		}
		list[i].Text = json.RawMessage(jsonNull)
		list = append(list, vendors.Field{Name: name, Text: plain})
	}
	return vendors.WriteFields(list)
}

// decrypt reads "iv.data", both in base 64, encrypted with AES in CBC mode.
func decrypt(text, key string) ([]byte, error) {
	block, err := newCipher(key)
	if err != nil {
		return nil, err
	}
	first, second, _ := strings.Cut(text, ".")
	iv, err1 := base64.StdEncoding.DecodeString(first)
	data, err2 := base64.StdEncoding.DecodeString(second)
	if err1 != nil || err2 != nil || len(iv) != aes.BlockSize || len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, errors.New("invalid encrypted data")
	}
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(data, data)
	padding := int(data[len(data)-1])
	if padding == 0 || padding > aes.BlockSize {
		return nil, errors.New("wrong decryption key")
	}
	return data[:len(data)-padding], nil
}
