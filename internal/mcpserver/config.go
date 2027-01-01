package mcpserver

import (
	"errors"
	"net/url"
	"strings"
)

// Config restricts the repositories exposed to the private MCP client.
// Callers must protect access to both the MCP server and the upstream API.
type Config struct {
	APIURL              string
	AllowedRepositories []string
}

func (c Config) Validate() error {
	u, err := url.Parse(c.APIURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("invalid API URL")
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
