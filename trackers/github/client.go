// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"bytes"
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
	maxPages     = 1000
	maxMessage   = 200
	timeout      = 30 * time.Second
)

type client struct {
	base  string
	token string
	http  *http.Client
	// status is the code of the last answer, 0 when there was none.
	status int
}

func newClient(base, token string) *client {
	origin, _ := url.Parse(base)
	return &client{base: base, token: token, http: &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Go turns a redirected write into a GET on 301, 302 and 303, which would answer success for nothing
			// written: such a redirect is not followed.
			if req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host || len(via) > maxRedirects ||
				req.Method != via[0].Method {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}}
}

// get sends GET <base><path> and returns the body of a 2xx answer, or the error to answer.
func (c *client) get(path string) ([]byte, *gungnir.TrackerError) {
	body, _, fail := c.fetch(c.base + path)
	return body, fail
}

// getAll reads every page of a list: path first, then each rel="next" URL of the Link header.
func (c *client) getAll(path string) ([][]byte, *gungnir.TrackerError) {
	origin, err := url.Parse(c.base)
	if err != nil {
		return nil, &gungnir.TrackerError{Kind: gungnir.TrackerErrorInvalid, Message: "the request URL is not valid"}
	}
	var pages [][]byte
	next := c.base + path
	for next != "" {
		if len(pages) == maxPages {
			return nil, &gungnir.TrackerError{Kind: gungnir.TrackerErrorInvalid, Message: "the list has more than 1000 pages"}
		}
		body, link, fail := c.fetch(next)
		if fail != nil {
			return nil, fail
		}
		pages = append(pages, body)
		next = nextLink(link)
		if next == "" {
			break
		}
		u, err := url.Parse(next)
		if err != nil || u.Scheme != origin.Scheme || u.Host != origin.Host {
			return nil, &gungnir.TrackerError{Kind: gungnir.TrackerErrorUnreachable, Message: "the next page is on another host"}
		}
	}
	return pages, nil
}

// nextLink returns the rel="next" URL of Link headers, or "".
func nextLink(values []string) string {
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			target, params, ok := strings.Cut(part, ">")
			target = strings.TrimSpace(target)
			if !ok || !strings.HasPrefix(target, "<") {
				continue
			}
			for _, p := range strings.Split(params, ";") {
				if strings.ReplaceAll(strings.TrimSpace(p), " ", "") == `rel="next"` {
					return target[1:]
				}
			}
		}
	}
	return ""
}

// fetch sends GET to a full URL and returns the body and Link headers of a 2xx answer.
func (c *client) fetch(target string) ([]byte, []string, *gungnir.TrackerError) {
	return c.send(http.MethodGet, target, nil)
}

// patch sends PATCH <base><path> with a JSON payload and returns the body of a 2xx answer.
func (c *client) patch(path string, payload any) ([]byte, *gungnir.TrackerError) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, &gungnir.TrackerError{Kind: gungnir.TrackerErrorInvalid, Message: "the update cannot be encoded"}
	}
	body, _, fail := c.send(http.MethodPatch, c.base+path, data)
	return body, fail
}

// post sends POST <base><path> with a JSON payload and returns the body of a 2xx answer.
func (c *client) post(path string, payload any) ([]byte, *gungnir.TrackerError) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, &gungnir.TrackerError{Kind: gungnir.TrackerErrorInvalid, Message: "the comment cannot be encoded"}
	}
	body, _, fail := c.send(http.MethodPost, c.base+path, data)
	return body, fail
}

// send sends one request to a full URL and returns the body and Link headers of a 2xx answer.
func (c *client) send(method, target string, payload []byte) ([]byte, []string, *gungnir.TrackerError) {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequest(method, target, rd)
	if err != nil {
		return nil, nil, &gungnir.TrackerError{Kind: gungnir.TrackerErrorInvalid, Message: "the request URL is not valid"}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	c.status = 0
	resp, err := c.http.Do(req)
	if err != nil {
		// err names the URL, never a header, but its text is not needed.
		return nil, nil, &gungnir.TrackerError{Kind: kindOf(nil, err), Message: "GitHub could not be reached"}
	}
	defer func() { _ = resp.Body.Close() }()
	c.status = resp.StatusCode
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(body) > maxResponse {
		return nil, nil, &gungnir.TrackerError{Kind: gungnir.TrackerErrorUnreachable, Message: "GitHub's answer could not be read"}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return body, resp.Header.Values("Link"), nil
	}
	kind := kindOf(resp, nil)
	message := c.failure(resp.StatusCode, body)
	// GitHub's secondary limit can come as a 403 that only its message tells from a refused credential.
	if resp.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(message), "secondary rate limit") {
		kind = gungnir.TrackerErrorRateLimited
	}
	return nil, nil, &gungnir.TrackerError{Kind: kind, Message: message}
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
	text := c.clean(m.Message)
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
		if resp.Header.Get("x-ratelimit-remaining") == "0" || resp.Header.Get("retry-after") != "" {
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

// clean hides the token in a GitHub message, drops control characters and cuts it to 200 characters.
func (c *client) clean(text string) string {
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
	return text
}
