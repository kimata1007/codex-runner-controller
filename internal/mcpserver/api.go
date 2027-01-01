package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type apiClient struct {
	base         string
	repositories []string
	client       *http.Client
}

type repository struct {
	URL      string `json:"url"`
	Revision string `json:"revision"`
}
type conversation struct {
	ID         string      `json:"id"`
	Title      string      `json:"title"`
	Status     string      `json:"status"`
	Repository *repository `json:"repository"`
}

type APIError struct{ Status int }

func (e *APIError) Error() string { return fmt.Sprintf("Runner API returned HTTP %d", e.Status) }

func (a *apiClient) call(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(a.base, "/")+path, reader)
	if err != nil {
		return errors.New("invalid Runner API request")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return errors.New("Runner API request failed; outcome may be unknown")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{Status: resp.StatusCode}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return errors.New("invalid Runner API response; outcome may be unknown")
	}
	return nil
}

func (a *apiClient) allowed(ctx context.Context, id string) (*conversation, error) {
	if !validID.MatchString(id) {
		return nil, errors.New("invalid conversation ID")
	}
	var c conversation
	if err := a.call(ctx, http.MethodGet, "/v1/conversations/"+url.PathEscape(id), nil, &c); err != nil {
		return nil, err
	}
	if c.ID != id || c.Repository == nil || !slices.Contains(a.repositories, c.Repository.URL) {
		return nil, errors.New("conversation is not accessible")
	}
	return &c, nil
}

func newAPI(c Config) *apiClient {
	return &apiClient{base: c.APIURL, repositories: c.AllowedRepositories, client: &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
