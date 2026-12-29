package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"
)

// Clone returns an independent client with the same settings and its own
// session. The capture start request blocks on the router until the capture
// ends, so it must not share the session lock of the regular query client.
func (c *Client) Clone() (*Client, error) {
	return c.CloneWithTimeout(c.config.Timeout)
}

// CloneWithTimeout is Clone with a different per-request timeout, used so the
// long-running capture.start request is not cut short by the normal query
// timeout.
func (c *Client) CloneWithTimeout(timeout time.Duration) (*Client, error) {
	config := c.config
	config.Timeout = timeout
	return New(config)
}

// DownloadCapture streams the router's current capture file to w. The caller
// is responsible for closing or discarding w on error.
func (c *Client) DownloadCapture(ctx context.Context, w io.Writer) (int64, error) {
	if w == nil {
		return 0, errors.New("download destination is required")
	}
	release, err := acquire(ctx, c.sessionLock)
	if err != nil {
		return 0, err
	}
	defer release()
	if c.stok == "" {
		if err := c.login(ctx, c.config.Username, c.config.Password); err != nil {
			return 0, err
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		response, err := c.openCaptureDownload(ctx)
		if err != nil {
			return 0, err
		}
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 {
			response.Body.Close()
			c.stok = ""
			if err := c.login(ctx, c.config.Username, c.config.Password); err != nil {
				return 0, err
			}
			continue
		}
		defer response.Body.Close()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return 0, &HTTPStatusError{Status: response.StatusCode}
		}
		n, err := io.Copy(w, response.Body)
		if err != nil {
			if ctx.Err() != nil {
				return n, ctx.Err()
			}
			return n, errors.New("router capture download was interrupted")
		}
		return n, nil
	}
	return 0, errors.New("router capture download authentication failed")
}

func (c *Client) openCaptureDownload(ctx context.Context) (*http.Response, error) {
	target := *c.endpoint
	target.Path = "/stok=" + c.stok + "/admin/system/download_capture"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, errors.New("unable to construct the router download request")
	}
	request.Header.Set("Accept", "*/*")
	request.Header.Set("Referer", c.endpoint.String()+"/")
	response, err := c.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// The URL carries the session token; never include it in the error.
		return nil, errors.New("router capture download request failed; check connectivity and TLS options")
	}
	return response, nil
}
