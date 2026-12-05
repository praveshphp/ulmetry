package ship

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/praveshphp/ulmetry/internal/version"
)

// ConfigPath serves a host's remote config.
const ConfigPath = "/ingest/v1/config"

// RemoteConfig is the server's answer: the org-wide and host documents
// and their version.
type RemoteConfig struct {
	Org     string `json:"org_yaml"`
	Host    string `json:"host_yaml"`
	Version uint64 `json:"version,string"`
}

// FetchConfig downloads the remote config for hostID.
func (s *Shipper) FetchConfig(ctx context.Context, hostID int64) (RemoteConfig, error) {
	var rc RemoteConfig
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+ConfigPath+"?host_id="+strconv.FormatInt(hostID, 10), nil)
	if err != nil {
		return rc, err
	}
	req.Header.Set("Authorization", "Bearer "+s.apiKey)
	req.Header.Set("User-Agent", "ulm-agent/"+version.Version)
	resp, err := s.client.Do(req)
	if err != nil {
		return rc, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return rc, fmt.Errorf("fetch remote config: %d %s", resp.StatusCode, msg)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rc)
	return rc, err
}
