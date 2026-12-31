package statsig

import (
	"errors"
	"strings"
	"sync"

	countrylookup "github.com/statsig-io/ip3country-go"
	"github.com/ua-parser/uap-go/uaparser"
)

// errUser is the error of a user without any id: the SDKs then answer false or an empty value.
var errUser = errors.New("USER_NOT_SPECIFIED: userID or customIDs is required")

// appKey is an entry added to the context to evaluate as another target app than the one of the environment. It is
// set by /v1/initialize only.
const appKey = "$statsigTargetAppID"

// Fields of a StatsigUser. fieldUserID is also the usual type of id of a rule.
const (
	fieldUserID     = "userID"
	fieldCustomIDs  = "customIDs"
	fieldCountry    = "country"
	fieldEmail      = "email"
	fieldLocale     = "locale"
	fieldIP         = "ip"
	fieldUserAgent  = "userAgent"
	fieldAppVersion = "appVersion"
)

// Other names that the SDKs accept for some fields.
const (
	snakeUserID     = "user_id"
	snakeAppVersion = "app_version"
	snakeUserAgent  = "user_agent"
	snakeIPAddress  = "ip_address"
	lowerIPAddress  = "ipaddress"
)

// user is the StatsigUser of the SDKs, read from its JSON format.
type user struct {
	userID, email, ip, userAgent, country, locale, appVersion string

	custom, private    map[string]any
	environment, ids   map[string]string
	targetApp          string
	hasTargetApp       bool
	agent              *uaparser.Client
	hashedID, hashedOf string
}

func parseUser(m map[string]any) (*user, error) {
	u := &user{
		userID: text(m, fieldUserID), email: text(m, fieldEmail), ip: text(m, fieldIP), userAgent: text(m, fieldUserAgent),
		country: text(m, fieldCountry), locale: text(m, fieldLocale), appVersion: text(m, fieldAppVersion),
		environment: texts(m, "statsigEnvironment"), ids: texts(m, fieldCustomIDs),
	}
	u.custom, _ = m["custom"].(map[string]any)
	u.private, _ = m["privateAttributes"].(map[string]any)
	u.targetApp, u.hasTargetApp = m[appKey].(string)
	if u.userID == "" && len(u.ids) == 0 {
		return nil, errUser
	}
	return u, nil
}

func text(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func texts(m map[string]any, key string) map[string]string {
	switch v := m[key].(type) {
	case map[string]string:
		return v
	case map[string]any:
		out := make(map[string]string, len(v))
		for k, x := range v {
			if s, ok := x.(string); ok {
				out[k] = s
			}
		}
		return out
	}
	return nil
}

// unit gives the id used for bucketing: the userID, or one of the custom ids.
func (u *user) unit(idType string) string {
	if idType == "" || strings.EqualFold(idType, "userid") {
		return u.userID
	}
	if v, ok := u.ids[idType]; ok {
		return v
	}
	return u.ids[strings.ToLower(idType)]
}

// field finds an attribute: the standard field first, then the custom and the private attributes.
func (u *user) field(name string) any {
	lower := strings.ToLower(name)
	var v any
	switch lower {
	case "userid", snakeUserID:
		v = u.userID
	case fieldEmail:
		v = u.email
	case fieldIP, lowerIPAddress, snakeIPAddress:
		v = u.ip
	case "useragent", snakeUserAgent:
		if u.userAgent != "" {
			v = u.userAgent
		}
	case fieldCountry:
		v = u.country
	case fieldLocale:
		v = u.locale
	case "appversion", snakeAppVersion:
		v = u.appVersion
	}
	if v != nil && v != "" {
		return v
	}
	for _, attributes := range []map[string]any{u.custom, u.private} {
		if x, ok := attributes[name]; ok {
			return x
		}
		if x, ok := attributes[lower]; ok {
			return x
		}
	}
	return v
}

func (u *user) environmentField(name string) string {
	if v, ok := u.environment[strings.ToLower(name)]; ok {
		return v
	}
	return u.environment[name]
}

// The two tables below are the ones embedded by the official Go SDK (ip3country-go is under the ISC licence, uap-go
// under Apache 2.0). They are large, and only loaded when a condition needs them.
//
//nolint:gochecknoglobals
var (
	countries = sync.OnceValue(countrylookup.New)
	agents    = sync.OnceValue(uaparser.NewFromSaved)
)

// countryOfIP only answers for the field "country", like the SDK.
func (u *user) countryOfIP(name string) string {
	if !strings.EqualFold(name, fieldCountry) {
		return ""
	}
	ip, ok := u.field(fieldIP).(string)
	if !ok {
		return ""
	}
	country, _ := countries().LookupIp(ip)
	return country
}

func (u *user) agentField(name string) string {
	ua, ok := u.field("useragent").(string)
	if !ok {
		return ""
	}
	if u.agent == nil {
		u.agent = agents().Parse(ua)
	}
	switch strings.ToLower(name) {
	case "os_name", "osname":
		return u.agent.Os.Family
	case "os_version", "osversion":
		return joinVersion(u.agent.Os.Major, u.agent.Os.Minor, u.agent.Os.Patch, u.agent.Os.PatchMinor)
	case "browser_name", "browsername":
		return u.agent.UserAgent.Family
	case "browser_version", "browserversion":
		return joinVersion(u.agent.UserAgent.Major, u.agent.UserAgent.Minor, u.agent.UserAgent.Patch)
	}
	return ""
}

func joinVersion(parts ...string) string {
	kept := parts[:0]
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, ".")
}
