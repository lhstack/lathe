package cli

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

// CodexError is safe to display and persist as a chat error. Only the request
// logger may use RequestDetail, after applying its provider-specific redactor.
type CodexError struct {
	public    string
	detail    CodexDetail
	transient bool
	rejected  bool // matching JSON-RPC rejection, never a timeout, EOF or notification
	cause     error
}

func (e *CodexError) Error() string    { return e.public }
func (e *CodexError) Unwrap() error    { return e.cause }
func (e *CodexError) GoString() string { return e.public }

type CodexDetail struct {
	Status                                        int
	Method, Type, Code, Param, RequestID, Message string
}

func (e *CodexError) RequestDetail() CodexDetail {
	d := e.detail
	if d.Message == "" {
		d.Message = e.public
	}
	return d
}

// Native profile credentials are opaque to Lathe. Do not forward arbitrary
// gateway text that the request logger cannot reliably redact.
func redactCodexSource(err error, o Options) {
	var failure *CodexError
	if !errors.As(err, &failure) {
		return
	}
	if o.Source == config.CLIAuthLocal {
		failure.detail = CodexDetail{Method: failure.detail.Method, Status: failure.detail.Status}
		return
	}
	var host string
	if u, err := url.Parse(o.BaseURL); err == nil {
		host = u.Hostname()
	}
	d := &failure.detail
	for _, field := range []*string{&d.Type, &d.Code, &d.Param, &d.RequestID, &d.Message} {
		for _, value := range []string{o.APIKey, host} {
			if value != "" {
				*field = strings.ReplaceAll(*field, value, "[redacted]")
			}
		}
	}
}

var (
	codexLabel = regexp.MustCompile(`^[a-zA-Z0-9_.:-][a-zA-Z0-9_.:\[\]-]{0,127}$`)
	codexHTTP  = regexp.MustCompile(`(?i)^(?:unexpected status|http(?:/[0-9.]+)?(?: status(?: code)?)?|status code)\s*[:=]?\s*([45][0-9]{2})\b`)
	codexReqID = regexp.MustCompile(`(?i)(?:^|,\s*)(?:x-)?request[ _-]?id\s*[:=]\s*([a-z0-9._-]{1,128})(?:[,\s]|$)`)
)

// Only inspect App Server error envelopes. Never pass through an entire frame,
// stderr, additionalDetails dump, or the arbitrary contents of JSON-RPC data.
func codexErrorDetail(method, raw string) CodexDetail {
	d := CodexDetail{Method: method}
	if len(raw) > 64<<10 || !gjson.Valid(raw) {
		return d
	}
	root := gjson.Parse(raw)
	if root.Type == gjson.String {
		d.readMessage(root.Str)
		return d
	}
	for _, v := range []gjson.Result{root, root.Get("data"), root.Get("error"), root.Get("data.error")} {
		if !v.IsObject() {
			continue
		}
		info := v.Get("codexErrorInfo")
		if info.Type == gjson.String {
			d.Type = diagnosticLabel(info)
		}
		for _, kind := range []string{"httpConnectionFailed", "responseStreamConnectionFailed", "responseStreamDisconnected", "responseTooManyFailedAttempts"} {
			if detail := info.Get(kind); detail.IsObject() {
				d.Type = kind
				d.readStatus(detail.Get("httpStatusCode").String())
			}
		}
		d.readFields(v)
		d.readMessage(v.Get("message").Str)
		if extra := strings.TrimSpace(v.Get("additionalDetails").Str); strings.HasPrefix(extra, "{") || codexHTTP.MatchString(extra) {
			d.readMessage(extra)
		}
	}
	return d
}

func diagnosticLabel(v gjson.Result) string {
	if (v.Type == gjson.String || v.Type == gjson.Number) && codexLabel.MatchString(v.String()) {
		return strings.Clone(v.String())
	}
	return ""
}

func (d *CodexDetail) readFields(v gjson.Result) {
	for _, key := range []string{"httpStatusCode", "status_code", "status"} {
		d.readStatus(v.Get(key).String())
	}
	for _, field := range []struct {
		key string
		dst *string
	}{
		{"type", &d.Type}, {"code", &d.Code}, {"param", &d.Param},
		{"requestId", &d.RequestID}, {"request_id", &d.RequestID},
	} {
		if label := diagnosticLabel(v.Get(field.key)); label != "" {
			*field.dst = label
		}
	}
}

// JSON-RPC error codes, UUID fragments and the word "Forbidden" are not
// evidence of an HTTP status.
func (d *CodexDetail) readStatus(value string) {
	if d.Status != 0 || len(value) != 3 {
		return
	}
	if n, err := strconv.Atoi(value); err == nil && n >= 400 && n < 600 {
		d.Status = n
	}
}

// Codex may put the gateway JSON and connection metadata in one message:
// "unexpected status 403 Forbidden: {...}, url: ..., request id: ...".
func (d *CodexDetail) readMessage(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if match := codexHTTP.FindStringSubmatch(text); match != nil {
		d.readStatus(match[1])
		tail := text[len(match[0]):]
		if i := strings.IndexAny(tail, ",:"); i >= 0 && tail[i] == ':' && !strings.HasPrefix(tail[i+1:], "//") {
			text = strings.TrimSpace(tail[i+1:])
		}
	}
	if strings.HasPrefix(text, "{") {
		dec := json.NewDecoder(strings.NewReader(text))
		var body json.RawMessage
		if dec.Decode(&body) != nil {
			return
		}
		root := gjson.ParseBytes(body)
		d.readFields(root)
		reason := root.Get("message").Str
		if inner := root.Get("error"); inner.IsObject() {
			d.readFields(inner)
			reason = inner.Get("message").Str
		}
		d.reason(reason)
		text = text[dec.InputOffset():]
	} else {
		reason, _, _ := strings.Cut(text, ", url:")
		d.reason(reason)
	}
	if match := codexReqID.FindStringSubmatch(text); match != nil {
		d.RequestID = strings.Clone(match[1])
	}
}

func (d *CodexDetail) reason(text string) {
	// Do not copy HTML pages, nested bodies, stack traces or multi-line dumps.
	if i := strings.IndexAny(text, "\r\n{<"); i >= 0 {
		text = text[:i]
	}
	text = strings.TrimSpace(text)
	if text != "" && len(text) <= 2048 && !strings.HasPrefix(text, "[") {
		d.Message = strings.Clone(text)
	}
}
