package mcpserver

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Config identifies one trusted user and the repositories that user can access.
// The upstream API remains a separate trust boundary and must not be public.
type Config struct {
	APIURL                    string
	ResourceURL               string
	IssuerURL                 string
	IntrospectionURL          string
	IntrospectionClientID     string
	IntrospectionClientSecret string
	AllowedSubject            string
	AllowedRepositories       []string
}

func (c Config) Validate() error {
	for _, v := range []struct {
		name, value string
		https       bool
	}{
		{"API URL", c.APIURL, false}, {"resource URL", c.ResourceURL, true},
		{"issuer URL", c.IssuerURL, true}, {"introspection URL", c.IntrospectionURL, true},
	} {
		u, err := url.Parse(v.value)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && (v.https || u.Scheme != "http")) {
			return fmt.Errorf("invalid %s", v.name)
		}
	}
	u, _ := url.Parse(c.ResourceURL)
	if u.Path != "/mcp" {
		return errors.New("resource URL must end in /mcp")
	}
	if c.IntrospectionClientID == "" || c.IntrospectionClientSecret == "" || c.AllowedSubject == "" {
		return errors.New("OAuth client credentials and allowed subject are required")
	}
	if len(c.AllowedRepositories) == 0 {
		return errors.New("at least one allowed repository is required")
	}
	for _, repo := range c.AllowedRepositories {
		u, err := url.Parse(repo)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path == "" || strings.TrimSpace(repo) != repo {
			return errors.New("allowed repositories must be exact HTTPS URLs without credentials, query, or fragment")
		}
	}
	return nil
}
