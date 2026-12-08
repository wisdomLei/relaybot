package extension

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

// RetryableError reports a SubmitEvents failure the adapter may retry with the
// same batch: HTTP 429 (backpressure or rate limit), any 5xx, or a transport
// failure that produced no response. errors.Is matches channel.ErrRateLimited
// for 429 and channel.ErrUnavailable for the other two cases; the transport
// cause, when there is one, is also reachable with errors.Is.
//
// A 429 means "this batch is unconfirmed", not "nothing was stored": the host
// validates the batch event by event and may have accepted a prefix before it
// ran out of quota. Retrying the whole batch is safe because the host
// de-duplicates by (adapterId, event.id).
type RetryableError struct {
	Action string
	// StatusCode is the HTTP status of the failed response, or 0 for a
	// transport failure.
	StatusCode int
	// RetryAfter is the server's Retry-After hint measured from the moment the
	// response was received. It is zero when the host sent none (or sent an
	// unusable value), in which case the adapter picks its own backoff.
	RetryAfter time.Duration
	// RetryAt is RetryAfter as an absolute time. Zero when there is no hint.
	RetryAt time.Time
	// Body is the truncated response body, if the host sent one.
	Body  string
	cause error
}

func (e *RetryableError) Error() string {
	var text strings.Builder
	text.WriteString("extension: ")
	if e.Action != "" {
		text.WriteString(e.Action)
		text.WriteString(" failed: ")
	}
	if e.StatusCode != 0 {
		fmt.Fprintf(&text, "HTTP %d", e.StatusCode)
		if e.StatusCode == http.StatusTooManyRequests {
			text.WriteString(" (rate limited or backpressure)")
		}
	} else {
		text.WriteString("transport error")
	}
	if e.RetryAfter > 0 {
		fmt.Fprintf(&text, "; retry after %s", e.RetryAfter)
	}
	if e.Body != "" {
		text.WriteString(": ")
		text.WriteString(e.Body)
	} else if e.cause != nil {
		text.WriteString(": ")
		text.WriteString(e.cause.Error())
	}
	return text.String()
}

// Unwrap exposes the retry category and the transport cause so callers can
// branch with errors.Is instead of matching the message text.
func (e *RetryableError) Unwrap() []error {
	category := channel.ErrUnavailable
	if e.StatusCode == http.StatusTooManyRequests {
		category = channel.ErrRateLimited
	}
	if e.cause != nil {
		return []error{category, e.cause}
	}
	return []error{category}
}

// retryableStatus reports whether a response status means "the same request
// may be retried": 429 and every 5xx.
func retryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || (status >= 500 && status <= 599)
}

// retryAfterHint parses a Retry-After header, which the HTTP spec allows to be
// either delta-seconds or an HTTP-date. Unusable values yield no hint.
func retryAfterHint(response *http.Response, now time.Time) (time.Duration, time.Time) {
	raw := strings.TrimSpace(response.Header.Get("Retry-After"))
	if raw == "" {
		return 0, time.Time{}
	}
	if seconds, err := strconv.Atoi(raw); err == nil && seconds >= 0 {
		wait := time.Duration(seconds) * time.Second
		return wait, now.Add(wait)
	}
	if at, err := http.ParseTime(raw); err == nil {
		wait := at.Sub(now)
		if wait < 0 {
			wait = 0
		}
		return wait, at
	}
	return 0, time.Time{}
}

// checkEventResponse turns a SubmitEvents response into nil or a typed error.
// Non-2xx statuses that are not retryable keep the historical text form.
func checkEventResponse(response *http.Response, action string, now time.Time) error {
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 32<<10))
	bodyText := strings.TrimSpace(string(body))
	status := response.StatusCode
	if retryableStatus(status) {
		wait, at := retryAfterHint(response, now)
		return &RetryableError{
			Action:     action,
			StatusCode: status,
			RetryAfter: wait,
			RetryAt:    at,
			Body:       bodyText,
		}
	}
	return fmt.Errorf("extension: %s failed: HTTP %d: %s", action, status, bodyText)
}

// retryableTransport wraps a transport failure as a RetryableError unless the
// caller's context already ended, in which case the failure is the caller's
// decision and must not be offered as retryable.
func retryableTransport(ctx context.Context, action string, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		err = urlErr.Err
	}
	return &RetryableError{Action: action, cause: err}
}
