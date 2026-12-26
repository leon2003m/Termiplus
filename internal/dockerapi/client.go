// Package dockerapi is a minimal client for the few Docker Engine API calls
// the gateway needs. It talks to the socket proxy, never to the socket.
package dockerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

var ErrNotFound = errors.New("not found")

// ErrForbidden is what a 403 from the socket proxy matches (errors.Is): the
// proxy's allowlist refused the call. The error text is unchanged.
var ErrForbidden = errors.New("forbidden by the socket proxy")

// ErrRefused is what an answer matches (errors.Is) in which Docker or the
// socket proxy definitely refused the call (403 or 409): nothing was done. After
// any other error the outcome of a call is unknown.
var ErrRefused = errors.New("refused")

// ErrHomeQuota is what a create matches (errors.Is) that the socket proxy
// refused because the home volume has no disk quota or a larger one than
// HOME_VOLUME_SIZE. It matches ErrForbidden too.
var ErrHomeQuota = errors.New("home volume without the configured quota")

// quotaRefusal is the proxy's text for it (internal/sockproxy, checkHome).
const quotaRefusal = "does not carry the configured quota"

// statusError is a Docker API (or proxy) answer with status >= 300.
type statusError struct {
	method, path string
	status       int
	body         string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("docker %s %s: %d %s", e.method, e.path, e.status, e.body)
}

func (e *statusError) Is(target error) bool {
	if target == ErrRefused {
		return e.status == http.StatusForbidden || e.status == http.StatusConflict
	}
	if e.status != http.StatusForbidden {
		return false
	}
	return target == ErrForbidden || (target == ErrHomeQuota && strings.Contains(e.body, quotaRefusal))
}

type Client struct {
	Base  string // e.g. http://sockproxy:2375
	Token string
	HTTP  *http.Client
}

func New(base, token string) *Client {
	return &Client{Base: base, Token: token, HTTP: &http.Client{Timeout: 90 * time.Second}}
}

type Container struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	Image string `json:"Image"` // ID of the image the container was created from
	State struct {
		Running   bool   `json:"Running"`
		Status    string `json:"Status"`
		StartedAt string `json:"StartedAt"` // RFC 3339; used for adopted containers
	} `json:"State"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		NetworkMode string `json:"NetworkMode"`
	} `json:"HostConfig"`
	// NetworkSettings.Networks lists every network the container is attached
	// to, including ones added after create with `docker network connect`.
	NetworkSettings struct {
		Networks map[string]struct{} `json:"Networks"`
	} `json:"NetworkSettings"`
}

type ListItem struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	State  string            `json:"State"`
	Labels map[string]string `json:"Labels"`
}

// checkPath refuses a request path that is not clean. Names are path
// escaped, so only an empty name, "." or ".." can still make a "//" or a dot
// segment that points at another endpoint.
func checkPath(p string) error {
	if path.Clean(p) != p {
		return fmt.Errorf("docker: invalid request path %q", p)
	}
	return nil
}

func (c *Client) do(ctx context.Context, method, p string, q url.Values, in, out any) error {
	if err := checkPath(p); err != nil {
		return err
	}
	u := c.Base + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("X-Proxy-Token", c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case resp.StatusCode == http.StatusNotModified: // already started / stopped
		return nil
	case resp.StatusCode >= 300:
		return &statusError{method: method, path: p, status: resp.StatusCode, body: string(bytes.TrimSpace(data))}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (c *Client) Inspect(ctx context.Context, name string) (*Container, error) {
	var ct Container
	if err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(name)+"/json", nil, nil, &ct); err != nil {
		return nil, err
	}
	return &ct, nil
}

// ImageID returns the ID of the image ref currently points to, or ErrNotFound.
func (c *Client) ImageID(ctx context.Context, ref string) (string, error) {
	var img struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodGet, "/images/"+ref+"/json", nil, nil, &img); err != nil {
		return "", err
	}
	return img.ID, nil
}

func (c *Client) List(ctx context.Context) ([]ListItem, error) {
	var out []ListItem
	err := c.do(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}}, nil, &out)
	return out, err
}

func (c *Client) CreateVolume(ctx context.Context, name string, labels map[string]string) error {
	return c.do(ctx, http.MethodPost, "/volumes/create", nil, map[string]any{"Name": name, "Labels": labels}, nil)
}

type Volume struct {
	Name      string            `json:"Name"`
	CreatedAt string            `json:"CreatedAt"` // RFC 3339
	Labels    map[string]string `json:"Labels"`
	Options   map[string]string `json:"Options"` // "size": the disk quota, if any
}

// InspectVolume returns an existing volume, or ErrNotFound if there is none.
func (c *Client) InspectVolume(ctx context.Context, name string) (*Volume, error) {
	var v Volume
	if err := c.do(ctx, http.MethodGet, "/volumes/"+url.PathEscape(name), nil, nil, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func (c *Client) Create(ctx context.Context, name string, spec any) error {
	return c.do(ctx, http.MethodPost, "/containers/create", url.Values{"name": {name}}, spec, nil)
}

func (c *Client) Start(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(name)+"/start", nil, nil, nil)
}

func (c *Client) Stop(ctx context.Context, name string, timeoutSec int) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(name)+"/stop", url.Values{"t": {fmt.Sprint(timeoutSec)}}, nil, nil)
}

// A busy workspace can need longer to end than Docker waits: Docker then answers
// "did not receive an exit event" although the kill goes on.
const (
	removeTries = 4
	slowKill    = "did not receive an exit event"
)

var removePause = time.Second // shorter in tests

// Remove force-removes a container; a missing one is no error. It tries again
// while Docker still waits for the container's processes to end.
func (c *Client) Remove(ctx context.Context, name string) error {
	for try := 1; ; try++ {
		err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(name), url.Values{"force": {"1"}}, nil, nil)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		var se *statusError
		if try == removeTries || !errors.As(err, &se) || se.status != http.StatusInternalServerError || !strings.Contains(se.body, slowKill) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(removePause):
		}
	}
}

// archiveHTTP is used for tar streams, which may take long; ctx bounds them.
var archiveHTTP = &http.Client{}

func (c *Client) archiveRequest(ctx context.Context, method, name string, body io.Reader) (*http.Response, error) {
	p := "/containers/" + url.PathEscape(name) + "/archive"
	if err := checkPath(p); err != nil {
		return nil, err
	}
	u := c.Base + p + "?" + url.Values{"path": {"/home/user"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-tar")
	}
	if c.Token != "" {
		req.Header.Set("X-Proxy-Token", c.Token)
	}
	hc := archiveHTTP
	if c.HTTP != nil && c.HTTP.Transport != nil {
		hc = &http.Client{Transport: c.HTTP.Transport}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		return nil, fmt.Errorf("docker %s archive: %d %s", method, resp.StatusCode, bytes.TrimSpace(data))
	}
	return resp, nil
}

// GetHomeArchive streams /home/user of container name (an archive helper) as
// a tar whose entries start with "user/". The caller closes it.
func (c *Client) GetHomeArchive(ctx context.Context, name string) (io.ReadCloser, error) {
	resp, err := c.archiveRequest(ctx, http.MethodGet, name, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// PutHomeArchive extracts tar (entries relative to /home/user) into
// /home/user of container name (an archive helper).
func (c *Client) PutHomeArchive(ctx context.Context, name string, tar io.Reader) error {
	resp, err := c.archiveRequest(ctx, http.MethodPut, name, tar)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// RemoveVolume deletes a volume (only when the proxy allows it).
func (c *Client) RemoveVolume(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name), nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// ProxyStats are the socket proxy's request counters.
type ProxyStats struct {
	Allowed int64 `json:"allowed"`
	Denied  int64 `json:"denied"`
	Failed  int64 `json:"failed"`
}

func (c *Client) ProxyStats(ctx context.Context) (ProxyStats, error) {
	var s ProxyStats
	err := c.do(ctx, http.MethodGet, "/termiplus/stats", nil, nil, &s)
	return s, err
}
