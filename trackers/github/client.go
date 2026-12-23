// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ouroboric-dev/gungnir"
)

const (
	maxResponse  = 10 << 20
	maxRedirects = 5
	maxMessage   = 200
	timeout      = 30 * time.Second
)

type client struct {
	base  string
	token string
	http  *http.Client
}

func newClient(base, token string) *client {
	origin, _ := url.Parse(base)
	return &client{base: base, token: token, http: &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host || len(via) > maxRedirects {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}}
}

// get sends GET <base><path> and returns the body of a 2xx answer, or the error to answer.
func (c *client) get(path string) ([]byte, *gungnir.TrackerError) {
	req, err := http.NewRequest(http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, &gungnir.TrackerError{Kind: gungnir.TrackerErrorInvalid, Message: "the request URL is not valid"}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// err names the URL, never a header, but its text is not needed.
		return nil, &gungnir.TrackerError{Kind: kindOf(nil, err), Message: "GitHub could not be reached"}
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(body) > maxResponse {
		return nil, &gungnir.TrackerError{Kind: gungnir.TrackerErrorUnreachable, Message: "GitHub's answer could not be read"}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return body, nil
	}
	return nil, &gungnir.TrackerError{Kind: kindOf(resp, nil), Message: c.failure(resp.StatusCode, body)}
}

// failure names the status code and at most 200 characters of GitHub's message.
func (c *client) failure(status int, body []byte) string {
	msg := fmt.Sprintf("GitHub answered status %d", status)
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &m) != nil || m.Message == "" {
		return msg
	}
	text := m.Message
	if c.token != "" {
		text = strings.ReplaceAll(text, c.token, "***")
	}
	text = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, text)
	if r := []rune(text); len(r) > maxMessage {
		text = string(r[:maxMessage])
	}
	return msg + ": " + text
}

// kindOf maps a response or a failure to an error kind.
func kindOf(resp *http.Response, err error) gungnir.TrackerErrorKind {
	if err != nil || resp == nil {
		return gungnir.TrackerErrorUnreachable
	}
	switch s := resp.StatusCode; {
	case s == http.StatusUnauthorized:
		return gungnir.TrackerErrorCredentialRefused
	case s == http.StatusTooManyRequests:
		return gungnir.TrackerErrorRateLimited
	case s == http.StatusForbidden:
		if resp.Header.Get("x-ratelimit-remaining") == "0" {
			return gungnir.TrackerErrorRateLimited
		}
		return gungnir.TrackerErrorCredentialRefused
	case s == http.StatusNotFound, s == http.StatusGone:
		return gungnir.TrackerErrorNotFound
	case s >= 400 && s < 500:
		return gungnir.TrackerErrorInvalid
	}
	// 5xx, and a redirect that was not followed.
	return gungnir.TrackerErrorUnreachable
}
