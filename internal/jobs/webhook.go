// Package jobs delivers terminal task snapshots from the PostgreSQL outbox.
package jobs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/d15labs/hel/internal/tasks"
)

type Outbox interface {
	NextDelivery(context.Context, time.Time) (*tasks.Delivery, error)
	FinishDelivery(context.Context, string, int, *time.Time) error
}

type Webhook struct {
	endpoint string
	secret   []byte
	client   *http.Client
}

func NewWebhook(endpoint, secret string) (*Webhook, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.Scheme != "https" || u.User != nil || u.Fragment != "" || len(secret) < 32 {
		return nil, errors.New("configure an HTTPS HEL_WEBHOOK_URL and HEL_WEBHOOK_SECRET of at least 32 bytes")
	}
	return &Webhook{endpoint: endpoint, secret: []byte(secret), client: &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

const webhookWorkers = 4

func (w *Webhook) Run(ctx context.Context, store Outbox) {
	var wg sync.WaitGroup
	for range webhookWorkers {
		wg.Go(func() { w.worker(ctx, store) })
	}
	wg.Wait()
}

func (w *Webhook) worker(ctx context.Context, store Outbox) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		delivery, err := store.NextDelivery(ctx, time.Now())
		if err != nil {
			slog.Error("lease webhook", "error", err)
		}
		if delivery == nil || err != nil {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				continue
			}
		}
		var retryAt *time.Time
		if !w.send(ctx, delivery.Task) {
			// Keep failed deliveries durable. Cap exponential backoff at ~17 minutes.
			next := time.Now().Add(time.Second << min(delivery.Attempt, 10))
			retryAt = &next
			if delivery.Attempt >= 12 {
				slog.Error("webhook attempts exhausted", "id", delivery.Task.ID)
			} else {
				slog.Warn("retrying webhook", "id", delivery.Task.ID, "attempt", delivery.Attempt, "next", next)
			}
		}
		if err := store.FinishDelivery(ctx, delivery.Task.ID, delivery.Attempt, retryAt); err != nil && ctx.Err() == nil {
			slog.Error("acknowledge webhook", "error", err)
		}
	}
}

func (w *Webhook) send(ctx context.Context, t tasks.Task) bool {
	body, err := json.Marshal(t)
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.endpoint, bytes.NewReader(body))
	if err != nil {
		return false
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, w.secret)
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-HEL-Timestamp", timestamp)
	req.Header.Set("X-HEL-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("Idempotency-Key", t.ID)
	res, err := w.client.Do(req)
	if err != nil {
		return false
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		res.Body.Close()
	}()
	return res.StatusCode >= 200 && res.StatusCode < 300
}
