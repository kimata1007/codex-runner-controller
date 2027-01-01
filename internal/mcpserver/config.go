package mcpserver

import (
	"errors"
	"net/url"
)

// Config identifies the Runner API for the private MCP client.
// Callers must protect access to both the MCP server and the upstream API.
type Config struct {
	APIURL string
}

func (c Config) Validate() error {
	u, err := url.Parse(c.APIURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("invalid API URL")
	}
	return nil
}
