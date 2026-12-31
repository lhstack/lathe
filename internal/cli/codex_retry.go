package cli

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"time"

	"github.com/tidwall/gjson"
)

// CodexRetryPolicy governs native chat only. Never invoke Model.Stream again:
// the second ADK call can be delivering results to a live dynamic tool.
type CodexRetryPolicy struct {
	Max         int
	Delay       time.Duration
	OnRetry     func(attempt, max int, err error, delay time.Duration)
	OnAttempt   func(attempt int)
	OnRecovered func()
	OnReconnect func(error)
}

func (m *Model) WithCodexRetry(policy CodexRetryPolicy) *Model {
	bound := *m
	bound.retry = policy
	return &bound
}

type codexRetries struct {
	policy                                 CodexRetryPolicy
	attempts, reconnects                   int
	started, confirmed, blocked, reporting bool
}

func (t *turn) nativeCodex(o Options, exe executable, dir string, req request) error {
	r := &t.retry
	for {
		if err := t.ctx.Err(); err != nil {
			return err
		}
		r.started, r.confirmed = false, false
		err := t.runNativeCodex(o, exe, dir, &req)
		if err == nil {
			r.recovered()
			return nil
		}
		if t.native.manual || !r.canRetry(err, req.singleUser) {
			return err
		}
		// The process is closed, and a failed turn has already saved its input
		// to that rollout. Never append it a second time to the same thread.
		if r.started {
			req.newThread(t.catalog)
		}
		redactCodexSource(err, o)
		if err := r.wait(t.ctx, err); err != nil {
			return err
		}
	}
}

func (r *codexRetries) remaining() int { return max(0, r.policy.Max-r.attempts) }

func (r *codexRetries) canRetry(err error, singleUser bool) bool {
	var failure *CodexError
	if r.blocked || r.remaining() == 0 || !errors.As(err, &failure) || !failure.transient {
		return false
	}
	if r.started {
		return singleUser && r.confirmed && failure.detail.Method == "回合执行"
	}
	// Only a direct RPC rejection is unambiguous. In particular, a broken
	// pipe, timeout, unsolicited notification or a failed bind never qualifies.
	if !failure.rejected {
		return false
	}
	switch failure.detail.Method {
	case "thread/resume", "thread/fork", "thread/start":
		return true
	case "turn/start":
		return singleUser
	}
	return false
}

func (r *codexRetries) wait(ctx context.Context, cause error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.attempts++
	r.reporting = true
	if r.policy.OnRetry != nil {
		r.policy.OnRetry(r.attempts, r.policy.Max, cause, r.policy.Delay)
	}
	timer := time.NewTimer(r.policy.Delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.policy.OnAttempt != nil {
		r.policy.OnAttempt(r.attempts + 1)
	}
	return nil
}

func (r *codexRetries) awaitFailure(v gjson.Result, thread, id string, failure *CodexError) bool {
	return !r.blocked && r.remaining() > 0 && failure.transient &&
		v.Get("willRetry").Type == gjson.False && v.Get("turnId").Str == id && v.Get("threadId").Str == thread
}

// Only inert lifecycle notifications may precede a host retry. Treat even
// unknown items and requests as possible effects, regardless of their status.
func (r *codexRetries) observe(method string, params gjson.Result, rpc bool) {
	if rpc || r.blocked {
		r.blocked = true
		return
	}
	switch method {
	case "turn/started", "turn/completed", "error":
		if items := params.Get("turn.items"); items.Exists() && (!items.IsArray() || len(items.Array()) != 0) {
			r.blocked = true
		}
		return
	case "thread/status/changed", "thread/readState/changed", "account/rateLimits/updated":
		return
	case "item/started", "item/completed":
		if params.Get("item.type").String() == "userMessage" {
			return
		}
	}
	r.blocked = true
}

var reconnectProgress = regexp.MustCompile(`^Reconnecting\.\.\. ([1-9][0-9]{0,2})/([1-9][0-9]{0,2})$`)

func (t *turn) reconnecting(v gjson.Result) error {
	r := &t.retry
	// Codex owns the reconnect, including its backoff and any server deadline.
	// Even an exhausted native retry must not trigger a second host retry loop.
	r.blocked = true
	if t.native == nil || t.native.manual {
		return nil
	}
	// Some gateways are surfaced as UnexpectedStatus, so the CLI may try
	// to reconnect even on an explicit authentication or policy rejection.
	failure := codexFailure("回合执行", v.Raw)
	if !failure.transient && permanentCodexRejection(failure.detail, v.Raw) {
		return failure
	}
	r.reconnects++
	attempt, limit := r.reconnects, max(r.reconnects, r.remaining())
	if m := reconnectProgress.FindStringSubmatch(v.Get("message").Str); m != nil {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		if a <= b {
			attempt, limit = a, b
		}
	}
	if attempt > r.remaining() {
		return failure
	}
	// The reconnect is part of the same request. Never pass through raw gateway
	// text or profile-specific data before source redaction has run.
	if r.policy.OnReconnect != nil {
		r.policy.OnReconnect(&CodexError{public: failure.Error(), detail: CodexDetail{
			Method: failure.detail.Method, Status: failure.detail.Status,
		}})
	}
	// Only the public classification reaches the UI; this isn't a host RPC.
	if t.native.Reconnecting != nil {
		r.reporting = true
		t.native.Reconnecting(r.attempts+attempt, r.attempts+min(limit, r.remaining()), errors.New(failure.Error()))
	}
	return nil
}

func permanentCodexRejection(d CodexDetail, raw string) bool {
	switch d.Status {
	case 400, 401, 403, 404, 422:
		return true
	}
	switch codexErrorKind(d, raw) {
	case "usageLimitExceeded", "sessionBudgetExceeded", "apiKeySpendLimitExceeded", "projectSpendLimitExceeded", "organizationSpendLimitExceeded", "gatewaySpendLimitExceeded", "unauthorized", "modelNotFound", "badRequest", "sandboxError", "contextWindowExceeded":
		return true
	}
	return false
}

func (r *codexRetries) recovered() {
	if !r.reporting {
		return
	}
	r.reporting = false
	r.reconnects = 0
	if r.policy.OnRecovered != nil {
		r.policy.OnRecovered()
	}
}
