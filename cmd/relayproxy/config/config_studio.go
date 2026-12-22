package config

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
	"github.com/thomaspoignant/go-feature-flag/internal"
	httpprovider "github.com/thomaspoignant/koanf-http-provider"
	"go.uber.org/zap"
)

// Studio holds the configuration to load the flagSets from GO Feature Flag Studio.
// When URL is set, the flagSets only come from Studio, the rest of the configuration
// still comes from the configuration file and the environment variables.
// Changes to the Studio configuration require restarting the relay proxy.
type Studio struct {
	// URL of the relay proxy configuration served by Studio, only its flagSets key is used.
	URL string `mapstructure:"url" koanf:"url"`

	// Headers (optional) are sent with every request, for example an Authorization header.
	Headers map[string][]string `mapstructure:"headers" koanf:"headers"`

	// PollingInterval (optional) is the time in milliseconds between two checks of the URL.
	// Default: 60000
	PollingInterval int `mapstructure:"pollingInterval" koanf:"pollinginterval"`

	// CacheFile (optional) keeps the last valid document, it is used when the URL is unreachable.
	CacheFile string `mapstructure:"cacheFile" koanf:"cachefile"`
}

// withRootDisableNotifier returns a copy of the flagSets where the disableNotifier of the relay proxy replaces
// the one of Studio, it is how a relay proxy opts out of notifiers that another relay proxy already sends.
func withRootDisableNotifier(flagSets []FlagSet, root CommonFlagSet) []FlagSet {
	if root.DisableNotifier == "" && !root.DisableNotifierOnInit {
		return flagSets
	}
	out := make([]FlagSet, len(flagSets))
	copy(out, flagSets)
	for i := range out {
		out[i].DisableNotifier = root.DisableNotifier
		out[i].DisableNotifierOnInit = root.DisableNotifierOnInit
	}
	return out
}

// parser returns the parser matching the extension of the URL path.
func (s Studio) parser() koanf.Parser {
	path, _, _ := strings.Cut(s.URL, "?") // pre-signed URLs have a query string after the extension
	return selectParserForFile(path)
}

// provider returns a koanf provider polling the URL.
func (s Studio) provider(parser koanf.Parser, log *zap.Logger) *httpprovider.HTTP {
	return httpprovider.Provider(s.URL,
		httpprovider.WithHeaders(s.Headers),
		httpprovider.WithPollInterval(time.Duration(s.PollingInterval)*time.Millisecond),
		httpprovider.WithCache(s.CacheFile),
		// Reject invalid flagSets before accepting their ETag or replacing the cache.
		httpprovider.WithValidate(func(content []byte) error {
			return validateStudioFlagSets(content, parser)
		}),
		httpprovider.WithOnFallback(func(fetchErr error, cachedAt time.Time) {
			log.Warn("studio unreachable, using the cached flagSets",
				zap.Error(studioError(fetchErr)), zap.Time("cachedAt", cachedAt))
		}),
	)
}

// studioError keeps validation and cache errors when the provider joins them with a failed fetch.
func studioError(err error) error {
	if err == nil {
		return nil
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		causes := joined.Unwrap()
		safe := make([]error, len(causes))
		for i, cause := range causes {
			safe[i] = studioError(cause)
		}
		return errors.Join(safe...)
	}
	if _, ok := errors.AsType[*url.Error](err); ok {
		return internal.HTTPError(err)
	}
	// The provider includes the server's reason phrase in its status errors.
	if status, ok := strings.CutPrefix(err.Error(), "httpprovider: unexpected status "); ok {
		code, _, _ := strings.Cut(status, " ")
		if n, parseErr := strconv.Atoi(code); parseErr == nil && len(code) == 3 {
			return fmt.Errorf("unexpected HTTP status %d", n)
		}
		return errors.New("unexpected HTTP status")
	}
	if strings.HasPrefix(err.Error(), "httpprovider: read body: ") {
		return internal.HTTPError(err)
	}
	return err
}

func validateStudioFlagSets(content []byte, parser koanf.Parser) error {
	values, err := parser.Unmarshal(content)
	if err != nil {
		return err
	}
	k := koanf.New(".")
	if err := k.Load(confmap.Provider(values, "."), nil); err != nil {
		return err
	}
	_, err = studioFlagSets(k)
	return err
}

// studioFlagSets reads and checks the flagSets of a studio document.
//
// An empty list is valid: Studio sends none once no flagset of the company has an API key, and
// the running flagSets and their API keys must then be removed (see Config.IsUsingFlagsets).
// A document without the flagSets key is not, so an answer that isn't Studio's (a wrong URL)
// can't clear them.
func studioFlagSets(k *koanf.Koanf) ([]FlagSet, error) {
	hasKey := false
	for key := range k.Raw() {
		// in any case, as the unmarshalling below matches it
		hasKey = hasKey || strings.EqualFold(key, "flagSets")
	}
	if !hasKey {
		return nil, errors.New("the studio document has no flagSets key")
	}
	var studioConf struct {
		FlagSets []FlagSet `koanf:"flagsets"`
	}
	if err := k.Unmarshal("", &studioConf); err != nil {
		return nil, err
	}
	if len(studioConf.FlagSets) == 0 {
		return studioConf.FlagSets, nil
	}
	return studioConf.FlagSets, (&Config{FlagSets: studioConf.FlagSets}).validateFlagSets()
}
