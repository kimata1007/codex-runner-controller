package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
)

const scope = "runner:use"

type introspection struct {
	Active     bool            `json:"active"`
	Subject    string          `json:"sub"`
	Scope      string          `json:"scope"`
	Audience   json.RawMessage `json:"aud"`
	Expiration int64           `json:"exp"`
}

func verifier(c Config, client *http.Client) auth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		form := url.Values{"token": {token}, "token_type_hint": {"access_token"}}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.IntrospectionURL, strings.NewReader(form.Encode()))
		if err != nil {
			return nil, auth.ErrInvalidToken
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(url.QueryEscape(c.IntrospectionClientID), url.QueryEscape(c.IntrospectionClientSecret))
		resp, err := client.Do(req)
		if err != nil {
			return nil, errors.New("token validation unavailable")
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, errors.New("token validation unavailable")
		}
		var v introspection
		if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&v) != nil {
			return nil, auth.ErrInvalidToken
		}
		var aud []string
		if json.Unmarshal(v.Audience, &aud) != nil {
			var one string
			if json.Unmarshal(v.Audience, &one) == nil {
				aud = []string{one}
			}
		}
		if !v.Active || v.Subject != c.AllowedSubject || !slices.Contains(aud, c.ResourceURL) || v.Expiration <= time.Now().Unix() {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{UserID: v.Subject, Expiration: time.Unix(v.Expiration, 0), Scopes: strings.Fields(v.Scope)}, nil
	}
}
