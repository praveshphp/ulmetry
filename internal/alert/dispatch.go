package alert

import (
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/smtp"
	"time"

	"github.com/praveshphp/ulmetry/internal/secrets"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

func base64Std(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// retryDelays are the waits before the 2nd and 3rd delivery attempts.
var retryDelays = []time.Duration{5 * time.Second, 30 * time.Second}

// Dispatcher delivers events to channels in the background, with retries,
// and logs every delivery in the notifications table.
type Dispatcher struct {
	store *secretStore
	log   *slog.Logger
	s     *senders
	queue chan job
}

type secretStore struct {
	*sqlstore.Store
	box *secrets.Box
}

type job struct {
	orgID    int64
	channels []int64
	event    Event
}

// NewDispatcher creates a Dispatcher. Run must be started for queued
// notifications to go out.
func NewDispatcher(store *sqlstore.Store, box *secrets.Box, smtpCfg SMTPConfig, log *slog.Logger) *Dispatcher {
	return &Dispatcher{
		store: &secretStore{store, box},
		log:   log,
		s: &senders{
			client:      &http.Client{Timeout: 15 * time.Second},
			telegramAPI: "https://api.telegram.org",
			smtp:        smtpCfg,
			sendMail:    smtp.SendMail,
		},
		queue: make(chan job, 1000),
	}
}

// Notify queues an event for the given channels (non-blocking).
func (d *Dispatcher) Notify(orgID int64, channelIDs []int64, e Event) {
	if len(channelIDs) == 0 {
		return
	}
	select {
	case d.queue <- job{orgID, channelIDs, e}:
	default:
		d.log.Error("notification queue full, dropping", "org_id", orgID, "rule", e.RuleName)
	}
}

// Run delivers queued notifications with a few worker goroutines until
// ctx is cancelled.
func (d *Dispatcher) Run(ctx context.Context) {
	done := make(chan struct{})
	for i := 0; i < 4; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for {
				select {
				case <-ctx.Done():
					return
				case j := <-d.queue:
					for _, ch := range j.channels {
						d.deliver(ctx, j.orgID, ch, j.event)
					}
				}
			}
		}()
	}
	for i := 0; i < 4; i++ {
		<-done
	}
}

func (d *Dispatcher) deliver(ctx context.Context, orgID, channelID int64, e Event) {
	ch, err := d.store.GetChannel(ctx, orgID, channelID)
	if err != nil {
		return // deleted meanwhile
	}
	var lastErr error
	attempts := 0
	for attempt := 0; attempt <= len(retryDelays); attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(retryDelays[attempt-1]):
			}
		}
		attempts++
		if lastErr = d.SendTo(ctx, ch, e); lastErr == nil {
			break
		}
	}
	status, msg := "sent", ""
	if lastErr != nil {
		status, msg = "failed", lastErr.Error()
		d.log.Warn("notification failed", "org_id", orgID, "channel", ch.Name, "err", lastErr)
	}
	if err := d.store.AddNotification(ctx, orgID, ch.ID, e.ID, status, msg, attempts); err != nil {
		d.log.Warn("log notification", "err", err)
	}
}

// SendTo sends one event to one channel now (one attempt).
func (d *Dispatcher) SendTo(ctx context.Context, ch sqlstore.Channel, e Event) error {
	cfg, err := OpenConfig(d.store.box, ch.Config)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return d.s.send(ctx, ch.Kind, cfg, e)
}

// Test sends a test message to a channel and returns the result.
func (d *Dispatcher) Test(ctx context.Context, ch sqlstore.Channel) error {
	err := d.SendTo(ctx, ch, Event{OrgID: ch.OrgID, Kind: "test", RuleName: "Test", At: time.Now(), Summary: "Channel: " + ch.Name})
	status, msg := "sent", ""
	if err != nil {
		status, msg = "failed", err.Error()
	}
	d.store.AddNotification(ctx, ch.OrgID, ch.ID, 0, status, msg, 1)
	return err
}
