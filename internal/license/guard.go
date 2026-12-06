package license

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/praveshphp/ulmetry/internal/quota"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Timings of the self-hosted licence rules.
const (
	TrialPeriod  = 14 * 24 * time.Hour // a new server works with 1 host this long without a key
	TrialHosts   = 1
	WarnBefore   = 14 * 24 * time.Hour // warn this long before a key expires
	GracePeriod  = 14 * 24 * time.Hour // after expiry, keep working this long
	checkinEvery = 24 * time.Hour
	retryEvery   = time.Hour
)

// DefaultServer is where self-hosted servers check in.
const DefaultServer = "https://app.aivapour.com"

// Settings keys on the self-hosted server.
const (
	settingKey     = "license_key"
	settingInstall = "license_install_id"
	settingStarted = "license_install_started"
	settingState   = "license_checkin"
)

// Licence states, as shown in Admin → Licence.
const (
	StateTrial    = "trial"    // no key, within the first 14 days
	StateNoKey    = "no_key"   // no key, trial over: no hosts accepted
	StateActive   = "active"   // valid key
	StateExpiring = "expiring" // valid key, ends within 14 days
	StateGrace    = "grace"    // key expired, within the 14-day grace period
	StateExpired  = "expired"  // key expired and grace over: no hosts accepted
	StateRevoked  = "revoked"  // the check-in said the key was withdrawn
)

// checkinState is what the server remembers about check-ins.
type checkinState struct {
	LastTry int64  `json:"last_try"`
	LastOK  int64  `json:"last_ok"`
	Message string `json:"message"` // from app.aivapour.com, or the error
	Revoked bool   `json:"revoked"`
}

// Guard applies the licence on a self-hosted server: how many hosts it may
// monitor, and the daily check-in. It is not used in SaaS mode.
type Guard struct {
	Store     *sqlstore.Store
	Pub       ed25519.PublicKey
	ServerURL string // DefaultServer unless overridden for testing
	Version   string
	Log       *slog.Logger
	HTTP      *http.Client
	Now       func() time.Time

	mu        sync.Mutex
	key       string
	payload   *Payload // nil without a valid key
	installID string
	started   time.Time
	state     checkinState

	// The hot path (every agent batch) reads these without the lock.
	limit  atomic.Int64 // hosts allowed (≥ 0)
	cutoff atomic.Int64 // highest host ID that is accepted (0 = none)
	dirty  atomic.Bool  // the host list changed: recompute cutoff

	noAutoCheckin bool // tests: SetKey does not check in by itself
}

func (g *Guard) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// Load reads the key and install details, creating the install ID and
// start time on the first run.
func (g *Guard) Load(ctx context.Context) error {
	if g.HTTP == nil {
		g.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if g.Log == nil {
		g.Log = slog.Default()
	}
	if g.ServerURL == "" {
		g.ServerURL = DefaultServer
	}
	id, err := g.Store.Setting(ctx, settingInstall)
	if err != nil {
		return err
	}
	if id == "" {
		b := make([]byte, 16)
		rand.Read(b)
		id = "inst_" + hex.EncodeToString(b)
		if err := g.Store.SetSetting(ctx, settingInstall, id); err != nil {
			return err
		}
	}
	started, _ := g.Store.Setting(ctx, settingStarted)
	startedAt, _ := strconv.ParseInt(started, 10, 64)
	if startedAt == 0 {
		startedAt = g.now().Unix()
		if err := g.Store.SetSetting(ctx, settingStarted, strconv.FormatInt(startedAt, 10)); err != nil {
			return err
		}
	}
	key, err := g.Store.Setting(ctx, settingKey)
	if err != nil {
		return err
	}
	raw, _ := g.Store.Setting(ctx, settingState)
	var st checkinState
	json.Unmarshal([]byte(raw), &st)

	g.mu.Lock()
	g.installID, g.started, g.state = id, time.Unix(startedAt, 0), st
	g.setKeyLocked(key)
	g.mu.Unlock()
	return g.Refresh(ctx)
}

// setKeyLocked parses key (an invalid stored key counts as none).
func (g *Guard) setKeyLocked(key string) {
	g.key, g.payload = key, nil
	if key == "" {
		return
	}
	if p, err := Parse(key, g.Pub); err == nil {
		g.payload = &p
	}
}

// SetKey checks and saves a key pasted in Admin → Licence ("" removes it),
// then checks in at once in the background.
func (g *Guard) SetKey(ctx context.Context, key string) error {
	key = strings.TrimSpace(key)
	if key != "" {
		if _, err := Parse(key, g.Pub); err != nil {
			return err
		}
	}
	if err := g.Store.SetSetting(ctx, settingKey, key); err != nil {
		return err
	}
	g.mu.Lock()
	g.setKeyLocked(key)
	g.state.Revoked = false // a new key gets a fresh chance; the check-in will tell
	g.saveStateLocked(ctx)
	g.mu.Unlock()
	if err := g.Refresh(ctx); err != nil {
		return err
	}
	if !g.noAutoCheckin {
		go g.Checkin(context.WithoutCancel(ctx))
	}
	return nil
}

// stateAt works out the licence state and the hosts allowed at now.
func (g *Guard) stateAt(now time.Time) (string, int) {
	switch {
	case g.payload != nil && g.state.Revoked:
		return StateRevoked, 0
	case g.payload != nil:
		exp := g.payload.ExpiresAt()
		switch {
		case now.Before(exp.Add(-WarnBefore)):
			return StateActive, g.payload.Hosts
		case now.Before(exp):
			return StateExpiring, g.payload.Hosts
		case now.Before(exp.Add(GracePeriod)):
			return StateGrace, g.payload.Hosts
		default:
			return StateExpired, 0
		}
	case now.Before(g.started.Add(TrialPeriod)):
		return StateTrial, TrialHosts
	default:
		return StateNoKey, 0
	}
}

// Refresh recomputes the host limit and which hosts are inside it. It runs
// every minute and after any change.
func (g *Guard) Refresh(ctx context.Context) error {
	g.mu.Lock()
	_, hosts := g.stateAt(g.now())
	g.mu.Unlock()
	g.limit.Store(int64(hosts))
	return g.recomputeCutoff(ctx)
}

func (g *Guard) recomputeCutoff(ctx context.Context) error {
	g.dirty.Store(false)
	n := int(g.limit.Load())
	if n <= 0 {
		g.cutoff.Store(0)
		return nil
	}
	id, ok, err := g.Store.NthHostID(ctx, n)
	if err != nil {
		g.dirty.Store(true) // try again next time
		return err
	}
	if !ok { // fewer hosts than allowed: all of them are fine
		id = 1<<63 - 1
	}
	g.cutoff.Store(id)
	return nil
}

// AllowNewHost is asked before a new host is registered; total is the
// number of hosts on the whole server.
func (g *Guard) AllowNewHost(total int) error {
	limit := int(g.limit.Load())
	if total >= limit {
		return g.refusal(limit)
	}
	g.dirty.Store(true) // the new host gets a higher ID than the cutoff
	return nil
}

// HostAllowed is called for every agent batch: hosts beyond the licence's
// count (the newest ones) are refused. Normally two atomic loads.
func (g *Guard) HostAllowed(ctx context.Context, hostID int64) error {
	if g.dirty.Load() {
		g.recomputeCutoff(ctx)
	}
	if hostID <= g.cutoff.Load() {
		return nil
	}
	return g.refusal(int(g.limit.Load()))
}

func (g *Guard) refusal(limit int) error {
	msg := fmt.Sprintf("the licence of this Ulmetry server covers %d host(s): data from this host is not accepted (see Admin → Licence)", limit)
	if limit == 0 {
		msg = "this Ulmetry server has no valid licence: data is not accepted (add a key under Admin → Licence)"
	}
	return &quota.Error{Status: http.StatusTooManyRequests, Msg: msg}
}

// Status is the licence as shown in Admin → Licence.
type Status struct {
	State       string    `json:"state"`
	Notice      string    `json:"notice"` // warning for admins ("" = none)
	HostsAllow  int       `json:"hosts_allowed"`
	HostsUsed   int       `json:"hosts_used"`
	HasKey      bool      `json:"has_key"`
	Customer    string    `json:"customer,omitempty"`
	Email       string    `json:"email,omitempty"`
	Kind        string    `json:"kind,omitempty"`
	LicenseID   int64     `json:"license_id,omitempty"`
	ExpiresAt   time.Time `json:"expires_at,omitzero"`
	TrialEndsAt time.Time `json:"trial_ends_at,omitzero"`
	InstallID   string    `json:"install_id"`
	LastCheckin time.Time `json:"last_checkin,omitzero"` // last successful one
	LastTry     time.Time `json:"last_try,omitzero"`
	Message     string    `json:"message,omitempty"`
	Server      string    `json:"server"`
	Release     bool      `json:"release"` // false: development build (development keys)
}

// Status returns the current licence state.
func (g *Guard) Status(ctx context.Context) Status {
	used, _ := g.Store.CountAllHosts(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	state, hosts := g.stateAt(now)
	st := Status{State: state, HostsAllow: hosts, HostsUsed: used, HasKey: g.payload != nil, InstallID: g.installID,
		Message: g.state.Message, Server: g.ServerURL, Release: IsRelease()}
	if g.state.LastOK > 0 {
		st.LastCheckin = time.Unix(g.state.LastOK, 0)
	}
	if g.state.LastTry > 0 {
		st.LastTry = time.Unix(g.state.LastTry, 0)
	}
	if p := g.payload; p != nil {
		st.Customer, st.Email, st.Kind, st.LicenseID, st.ExpiresAt = p.Customer, p.Email, p.Kind, p.ID, p.ExpiresAt()
	} else {
		st.TrialEndsAt = g.started.Add(TrialPeriod)
	}
	st.Notice = notice(st, now)
	return st
}

// notice is the warning shown to admins across the dashboard.
func notice(st Status, now time.Time) string {
	days := func(t time.Time) int { return int(t.Sub(now).Hours()/24) + 1 }
	switch st.State {
	case StateTrial:
		return fmt.Sprintf("No licence key yet: this server accepts %d host for %d more day(s). Get a key from your Ulmetry provider (free for 1 host) and paste it under Admin → Licence.", TrialHosts, days(st.TrialEndsAt))
	case StateNoKey:
		return "No licence key: this server does not accept monitoring data. Add a key under Admin → Licence."
	case StateExpiring:
		return fmt.Sprintf("The licence key expires in %d day(s). Check Admin → Licence.", days(st.ExpiresAt))
	case StateGrace:
		return fmt.Sprintf("The licence key has expired: data stops being accepted in %d day(s). Check Admin → Licence.", days(st.ExpiresAt.Add(GracePeriod)))
	case StateExpired:
		return "The licence key has expired: this server does not accept monitoring data. Renew it under Admin → Licence."
	case StateRevoked:
		return "The licence key was withdrawn: this server does not accept monitoring data. See Admin → Licence."
	}
	if st.HostsAllow > 0 && st.HostsUsed > st.HostsAllow {
		return fmt.Sprintf("This server has %d hosts but its licence covers %d: the newest hosts' data is not accepted.", st.HostsUsed, st.HostsAllow)
	}
	return ""
}

// ---- Check-in ----

// CheckinRequest is what a self-hosted server sends daily. Nothing else
// leaves the server: no host names, metrics or logs.
type CheckinRequest struct {
	InstallID string `json:"install_id"`
	Key       string `json:"key,omitempty"`
	Version   string `json:"version"`
	OS        string `json:"os"` // e.g. linux/amd64
	Hosts     int    `json:"hosts"`
	Orgs      int    `json:"orgs"`
}

// CheckinResponse is app.aivapour.com's answer.
type CheckinResponse struct {
	Status  string `json:"status"`            // ok, trial, revoked, invalid, unknown
	Key     string `json:"key,omitempty"`     // a newer key (renewal) to use from now on
	Message string `json:"message,omitempty"` // shown in Admin → Licence
}

// Checkin reports to app.aivapour.com and applies the answer: a renewed
// key is saved, a revocation stops data. Network errors change nothing:
// the server keeps working on its key until it expires.
func (g *Guard) Checkin(ctx context.Context) error {
	hosts, _ := g.Store.CountAllHosts(ctx)
	orgs, _ := g.Store.CountOrgs(ctx)
	g.mu.Lock()
	req := CheckinRequest{InstallID: g.installID, Key: g.key, Version: g.Version,
		OS: runtime.GOOS + "/" + runtime.GOARCH, Hosts: hosts, Orgs: orgs}
	g.state.LastTry = g.now().Unix()
	g.mu.Unlock()

	resp, err := g.post(ctx, req)
	g.mu.Lock()
	defer func() {
		g.saveStateLocked(ctx)
		g.mu.Unlock()
		g.Refresh(ctx)
	}()
	if err != nil {
		g.state.Message = "Could not reach " + g.ServerURL + ": " + err.Error()
		return err
	}
	g.state.LastOK = g.now().Unix()
	g.state.Message = resp.Message
	g.state.Revoked = resp.Status == "revoked"
	if resp.Key != "" && resp.Key != g.key {
		if p, err := Parse(resp.Key, g.Pub); err == nil && (g.payload == nil || p.ID == g.payload.ID) {
			if err := g.Store.SetSetting(ctx, settingKey, resp.Key); err == nil {
				g.setKeyLocked(resp.Key)
				g.Log.Info("licence key renewed", "license_id", p.ID, "hosts", p.Hosts, "expires", p.ExpiresAt().Format("2006-01-02"))
			}
		}
	}
	return nil
}

func (g *Guard) post(ctx context.Context, req CheckinRequest) (CheckinResponse, error) {
	var out CheckinResponse
	body, _ := json.Marshal(req)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(g.ServerURL, "/")+"/api/v1/license/checkin", bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "ulm-server/"+g.Version)
	resp, err := g.HTTP.Do(r)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Status == "" {
		return out, errors.New("unexpected answer from the licence server")
	}
	return out, nil
}

func (g *Guard) saveStateLocked(ctx context.Context) {
	raw, _ := json.Marshal(g.state)
	if err := g.Store.SetSetting(ctx, settingState, string(raw)); err != nil {
		g.Log.Warn("save licence state", "err", err)
	}
}

// Run refreshes the limit every minute and checks in daily (hourly after a
// failure), starting a minute after start-up.
func (g *Guard) Run(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	nextCheckin := g.now().Add(time.Minute)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := g.Refresh(ctx); err != nil {
				g.Log.Warn("licence refresh", "err", err)
			}
			if g.now().After(nextCheckin) {
				if err := g.Checkin(ctx); err != nil {
					g.Log.Warn("licence check-in failed", "server", g.ServerURL, "err", err)
					nextCheckin = g.now().Add(retryEvery)
				} else {
					nextCheckin = g.now().Add(checkinEvery)
				}
			}
		}
	}
}
