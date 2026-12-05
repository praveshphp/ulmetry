// Package dockerapi is a deliberately small client for the Docker Engine
// API over its Unix socket: just what the agent needs (list, inspect,
// one-shot stats, log streams). The official SDK would add megabytes.
package dockerapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// Client talks to one Docker daemon. Safe for concurrent use.
type Client struct {
	http *http.Client
}

// New returns a client for the socket at path (usually /var/run/docker.sock).
func New(socket string) *Client {
	tr := &http.Transport{
		// Every request goes to the Unix socket, whatever the URL host.
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:        4,
		MaxIdleConnsPerHost: 4,
	}
	// No client timeout: log streams are long-lived. Callers pass contexts.
	return &Client{http: &http.Client{Transport: tr}}
}

// Get performs GET path and returns the response (status 200 only).
func (c *Client) Get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("docker %s: %s", path, resp.Status)
	}
	return resp, nil
}

func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	resp, err := c.Get(ctx, path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(v)
}

// Summary is one entry of GET /containers/json.
type Summary struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Image  string            `json:"Image"`
	Labels map[string]string `json:"Labels"`
	State  string            `json:"State"`
}

// List returns running containers, or all containers when all is true.
func (c *Client) List(ctx context.Context, all bool) ([]Summary, error) {
	path := "/containers/json"
	if all {
		path += "?all=1"
	}
	var out []Summary
	return out, c.getJSON(ctx, path, &out)
}

// Info is the part of GET /containers/{id}/json the agent uses.
type Info struct {
	RestartCount int `json:"RestartCount"`
	State        struct {
		Status    string    `json:"Status"`
		StartedAt time.Time `json:"StartedAt"`
		Health    *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	Config struct {
		Tty   bool   `json:"Tty"`
		Image string `json:"Image"`
	} `json:"Config"`
}

// Inspect returns details of one container.
func (c *Client) Inspect(ctx context.Context, id string) (Info, error) {
	var info Info
	return info, c.getJSON(ctx, "/containers/"+id+"/json", &info)
}

// Stats is the part of GET /containers/{id}/stats the agent uses.
type Stats struct {
	CPU struct {
		Usage struct {
			Total uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		System     uint64 `json:"system_cpu_usage"`
		OnlineCPUs uint32 `json:"online_cpus"`
	} `json:"cpu_stats"`
	Memory struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
	Blkio struct {
		ServiceBytes []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

// MemoryUsed is usage minus reclaimable page cache, as `docker stats` shows.
func (s *Stats) MemoryUsed() uint64 {
	cache := s.Memory.Stats["inactive_file"]                // cgroup v2
	if v, ok := s.Memory.Stats["total_inactive_file"]; ok { // cgroup v1
		cache = v
	}
	if cache > s.Memory.Usage {
		return 0
	}
	return s.Memory.Usage - cache
}

// OneShotStats returns a single stats sample immediately ("one-shot"
// skips Docker's 1–2 s sampling wait; the caller computes rates).
func (c *Client) OneShotStats(ctx context.Context, id string) (Stats, error) {
	var s Stats
	return s, c.getJSON(ctx, "/containers/"+id+"/stats?stream=false&one-shot=true", &s)
}
