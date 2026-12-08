// Package push sends reports to NMS with bounded retries and symmetric jitter.
//
// Retry policy mirrors the user's go-infra rule: actual backoff =
// base * (1 +- jitter), clamped to >= 0 and <= max. A one-sided positive
// jitter would clamp at the upper bound and cause a thundering herd.
//
// The Pusher reads the config snapshot from the Store on every send, so a hot
// reload of nms.url / retry settings takes effect on the next report without
// restarting the daemon. The HTTP client is cached and rebuilt only when TLS
// settings change (rebuilding every time would discard the connection pool).
package push

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"ismad/internal/collector"
	"ismad/internal/config"
	"ismad/internal/spool"
)

// Pusher sends reports. It is safe for concurrent use.
type Pusher struct {
	store *config.Store
	log   *zap.Logger
	spool *spool.Spool
	cache atomic.Pointer[clientCache]
	rng   *rand.Rand
}

type clientCache struct {
	key string
	cli *http.Client
}

func New(store *config.Store, log *zap.Logger, sp *spool.Spool) (*Pusher, error) {
	p := &Pusher{
		store: store,
		log:   log,
		spool: sp,
		// Seed with rand.Uint64() (auto-seeded by the runtime) instead of
		// converting time.Now().UnixNano(), which is a signed int64 and would
		// trip gosec G115 on the uint64 conversion.
		rng: rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())),
	}
	// Fail fast on a bad TLS config at startup.
	cfg := store.Load()
	if _, err := buildClient(cfg.NMS.TLS, time.Duration(cfg.NMS.Timeout)); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Pusher) client(cfg *config.Config) (*http.Client, error) {
	key := fmt.Sprintf("%t|%s|%s|%s|%s",
		cfg.NMS.TLS.InsecureSkipVerify, cfg.NMS.TLS.CAFile,
		cfg.NMS.TLS.CertFile, cfg.NMS.TLS.KeyFile, cfg.NMS.Timeout.String())
	if c := p.cache.Load(); c != nil && c.key == key {
		return c.cli, nil
	}
	cli, err := buildClient(cfg.NMS.TLS, time.Duration(cfg.NMS.Timeout))
	if err != nil {
		return nil, err
	}
	p.cache.Store(&clientCache{key: key, cli: cli})
	return cli, nil
}

func buildClient(tlsCfg config.TLS, timeout time.Duration) (*http.Client, error) {
	t := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: tlsCfg.InsecureSkipVerify, //nolint:gosec // explicitly configurable, legacy uses -k
	}
	if tlsCfg.CAFile != "" {
		pem, err := os.ReadFile(tlsCfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read ca_file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ca_file contains no valid certificates")
		}
		t.RootCAs = pool
	}
	if tlsCfg.CertFile != "" && tlsCfg.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(tlsCfg.CertFile, tlsCfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("load client certificate: %w", err)
		}
		t.Certificates = []tls.Certificate{cert}
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig:     t,
			MaxIdleConns:        16,
			MaxIdleConnsPerHost: 8,
			IdleConnTimeout:     90 * time.Second,
		},
	}, nil
}

// send pushes a single report with retries and never touches the spool. It is
// the primitive both SendOnce and Replay build on.
func (p *Pusher) send(ctx context.Context, r collector.Report) error {
	cfg := p.store.Load() // current snapshot
	if !cfg.Push.Enabled {
		return nil
	}
	body, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("marshal report: %w", err)
	}
	url := cfg.NMS.URL
	attempts := cfg.Push.Retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	cli, err := p.client(cfg)
	if err != nil {
		return err
	}

	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if cfg.Push.LogPayload {
			attemptSuffix := ""
			if attempt > 1 {
				attemptSuffix = fmt.Sprintf(" (attempt %d/%d)", attempt, attempts)
			}
			p.log.Info("Sending payload: " + string(body) + attemptSuffix)
		}
		status, err := p.post(ctx, cli, url, body)
		if err == nil && status >= 200 && status < 300 {
			if cfg.Push.LogPayload {
				p.log.Info("Send success",
					zap.String("basis", fmt.Sprintf("http_code=%d", status)),
					zap.String("component", r.ComponentName))
			}
			if attempt > 1 {
				p.log.Info("push recovered", zap.String("component", r.ComponentName), zap.Int("attempt", attempt))
			}
			return nil
		}
		if err != nil {
			lastErr = fmt.Errorf("transport error: %w", err)
		} else {
			lastErr = fmt.Errorf("NMS rejected: http_code=%d", status)
		}
		if attempt < attempts {
			delay := p.backoff(cfg, attempt)
			p.log.Warn("push attempt failed",
				zap.String("component", r.ComponentName),
				zap.Int("attempt", attempt),
				zap.Int("max_attempts", attempts),
				zap.Duration("retry_after", delay),
				zap.String("basis", lastErr.Error()),
			)
			if !sleepCtx(ctx, delay) {
				return ctx.Err()
			}
		}
	}
	p.log.Error("push failed after all attempts",
		zap.String("component", r.ComponentName),
		zap.Int("attempts", attempts),
		zap.String("basis", lastErr.Error()),
		zap.String("url", url),
		zap.String("payload", func() string {
			if cfg.Push.LogPayload {
				return string(body)
			}
			return "(disabled by push.log_payload)"
		}()),
	)
	return lastErr
}

// SendOnce sends a single report with retries. On final failure the report is
// handed to the spool if enabled.
//
// Replay deliberately does not use this: replaying an entry that fails again
// would append a second copy of it, doubling the spool on every attempt.
func (p *Pusher) SendOnce(ctx context.Context, r collector.Report) error {
	err := p.send(ctx, r)
	if err != nil && p.spool != nil {
		p.spool.Append(r)
	}
	return err
}

func (p *Pusher) post(ctx context.Context, cli *http.Client, url string, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ismad/1.0")
	resp, err := cli.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()
	return resp.StatusCode, nil
}

// backoff computes base * (1 +- jitter), clamped to [0, max].
func (p *Pusher) backoff(cfg *config.Config, attempt int) time.Duration {
	r := cfg.Push.Retry
	base := time.Duration(r.InitialBackoff)
	for i := 1; i < attempt; i++ {
		base *= 2
		if base >= time.Duration(r.MaxBackoff) {
			base = time.Duration(r.MaxBackoff)
			break
		}
	}
	if base > time.Duration(r.MaxBackoff) {
		base = time.Duration(r.MaxBackoff)
	}
	if r.Jitter > 0 {
		factor := 1 + (p.rng.Float64()*2-1)*r.Jitter // symmetric
		factor = math.Max(0, factor)
		base = time.Duration(float64(base) * factor)
	}
	if base < 0 {
		base = 0
	}
	return base
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Replay failed reports from the spool. Called once at daemon startup.
func (p *Pusher) Replay(ctx context.Context) error {
	if p.spool == nil {
		return nil
	}
	p.log.Info("spool replay started")
	if err := p.spool.Replay(ctx, p.send); err != nil {
		return fmt.Errorf("spool replay: %w", err)
	}
	p.log.Info("spool replay finished")
	return nil
}
