package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

const maxConfigBackupBytes = 64 << 20

// ConfigBackup is a downloaded router configuration archive.
type ConfigBackup struct {
	Data     []byte
	Filename string
}

func safeAdminPath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("router did not return a configuration endpoint")
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return "", errors.New("router returned an invalid configuration endpoint")
	}
	if !strings.HasPrefix(decoded, "/admin/") || strings.Contains(decoded, "..") || strings.ContainsAny(decoded, "?#\r\n") {
		return "", errors.New("router returned an unsupported configuration endpoint")
	}
	return decoded, nil
}

func (c *Client) sessionURL(path string) string {
	target := *c.endpoint
	target.Path = "/stok=" + c.stok + path
	return target.String()
}

// BackupConfig asks the router to produce a configuration archive and downloads it.
func (c *Client) BackupConfig(ctx context.Context) (*ConfigBackup, error) {
	response, err := c.request(ctx, map[string]any{"method": "do", "system": map[string]any{"download_conf": nil}})
	if err != nil {
		return nil, err
	}
	rawURL, _ := response["url"].(string)
	path, err := safeAdminPath(rawURL)
	if err != nil {
		return nil, err
	}

	release, err := acquire(ctx, c.sessionLock)
	if err != nil {
		return nil, err
	}
	defer release()
	if c.stok == "" {
		if err := c.login(ctx, c.config.Username, c.config.Password); err != nil {
			return nil, err
		}
	}
	var resp *http.Response
	for attempt := 0; attempt < 2; attempt++ {
		request, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, c.sessionURL(path), nil)
		if reqErr != nil {
			return nil, errors.New("unable to construct the router config request")
		}
		request.Header.Set("Accept", "application/octet-stream, */*")
		request.Header.Set("Referer", c.endpoint.String()+"/")
		resp, err = c.http.Do(request)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("router config download failed; check connectivity and TLS options")
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			resp.Body.Close()
			c.stok = ""
			if err := c.login(ctx, c.config.Username, c.config.Password); err != nil {
				return nil, err
			}
			continue
		}
		break
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPStatusError{Status: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxConfigBackupBytes+1))
	if err != nil {
		return nil, errors.New("router config download was interrupted")
	}
	if len(data) > maxConfigBackupBytes {
		return nil, errors.New("router config backup exceeds the supported 64 MiB limit")
	}
	if len(data) == 0 {
		return nil, errors.New("router returned an empty config backup")
	}
	filename := "config.bin"
	if disposition := resp.Header.Get("Content-Disposition"); disposition != "" {
		if match := regexp.MustCompile(`filename="?([^";]+)"?`).FindStringSubmatch(disposition); len(match) == 2 {
			filename = match[1]
		}
	}
	return &ConfigBackup{Data: data, Filename: filepath.Base(filename)}, nil
}

// RestoreConfig uploads a configuration archive and asks the router to import
// it. Most firmware revisions reboot after accepting the upload, so a
// transport error after the upload may still mean the archive was accepted.
func (c *Client) RestoreConfig(ctx context.Context, data []byte, filename string) (map[string]any, error) {
	if c.config.ReadOnly {
		return nil, ErrReadOnly
	}
	if len(data) == 0 {
		return nil, errors.New("configuration archive is empty")
	}
	if filename == "" {
		filename = "config.bin"
	}
	response, err := c.request(ctx, map[string]any{"method": "do", "system": map[string]any{"upload_conf": nil}})
	if err != nil {
		return nil, err
	}
	rawURL, _ := response["url"].(string)
	path, err := safeAdminPath(rawURL)
	if err != nil {
		return nil, err
	}

	release, err := acquire(ctx, c.sessionLock)
	if err != nil {
		return nil, err
	}
	defer release()
	if c.stok == "" {
		if err := c.login(ctx, c.config.Username, c.config.Password); err != nil {
			return nil, err
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		body := &bytes.Buffer{}
		writer := multipart.NewWriter(body)
		part, writeErr := writer.CreateFormFile("archive", filename)
		if writeErr != nil {
			return nil, errors.New("unable to build the configuration upload")
		}
		if _, writeErr = part.Write(data); writeErr != nil {
			return nil, errors.New("unable to build the configuration upload")
		}
		if writeErr = writer.Close(); writeErr != nil {
			return nil, errors.New("unable to build the configuration upload")
		}
		request, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, c.sessionURL(path), bytes.NewReader(body.Bytes()))
		if reqErr != nil {
			return nil, errors.New("unable to construct the router configuration upload")
		}
		request.Header.Set("Content-Type", writer.FormDataContentType())
		request.Header.Set("Accept", "application/json, */*")
		request.Header.Set("Referer", c.endpoint.String()+"/")
		resp, doErr := c.http.Do(request)
		if doErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("router configuration upload failed; the router may already be rebooting")
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			resp.Body.Close()
			c.stok = ""
			if err := c.login(ctx, c.config.Username, c.config.Password); err != nil {
				return nil, err
			}
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, &HTTPStatusError{Status: resp.StatusCode}
		}
		content, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if len(bytes.TrimSpace(content)) == 0 {
			return map[string]any{}, nil
		}
		decoder := json.NewDecoder(bytes.NewReader(content))
		decoder.UseNumber()
		var result map[string]any
		if decodeErr := decoder.Decode(&result); decodeErr != nil {
			return map[string]any{"raw": string(content)}, nil
		}
		if code, ok := integer(result["error_code"]); ok && code != 0 {
			return nil, &APIError{Code: code}
		}
		return result, nil
	}
	return nil, errors.New("router configuration upload authentication failed")
}
