package github

import (
	"context"
	"errors"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var queryStart = regexp.MustCompile(`^\s*(?:query\b|\{)`)
var writes = regexp.MustCompile(`(?i)\b(?:mutation|subscription)\b`)

// ErrNotFound means unavailable to this reader. It cannot establish deletion.
var ErrNotFound = errors.New("GitHub resource unavailable to reader")

// NativeHTTPStatus reports only the numeric status for recovery records.
func NativeHTTPStatus(err error) int {
	if err == nil {
		return 0
	}
	match := httpStatus.FindStringSubmatch(err.Error())
	if match == nil {
		return 0
	}
	n, _ := strconv.Atoi(match[1])
	return n
}

var httpStatus = regexp.MustCompile(`\bHTTP ([1-5][0-9]{2})\b`)
var notFound = regexp.MustCompile(`\bHTTP 404\b`)
var ErrAccessDenied = errors.New("GitHub read access denied")
var denied = regexp.MustCompile(`(?i)HTTP 40[13]\b|permission denied|not authenticated|authentication failed|resource not accessible|bad credentials`)
var permanent = regexp.MustCompile(`(?i)HTTP (?:401|403|429)|not authenticated|authentication failed|bad credentials|rate limit`)
var transient = regexp.MustCompile(`(?i)HTTP 5[0-9][0-9]\b|error connecting to|TLS handshake timeout|connection reset|connection refused|unexpected EOF|no such host|context deadline exceeded|net/http:.*timeout`)

func retryableRead(method, path string, body value.Map) bool {
	if path == "" || strings.HasPrefix(path, "-") {
		return false
	}
	if path != "graphql" {
		return method == "GET" && body == nil
	}
	query := value.String(body["query"])
	return (method == "POST" || method == "GET") && queryStart.MatchString(query) && !writes.MatchString(query)
}

// Only a failed native read supplies this marker. Decoding, authentication,
// journaling and validation failures must never cause another invocation.
type transientRead struct{ cause error }

func (e *transientRead) Error() string { return e.cause.Error() }
func (e *transientRead) Unwrap() error { return e.cause }
func readFailure(err error, stderr *nativeAPIOutput) error {
	var exit interface{ ExitCode() int }
	if err != nil && (errors.As(err, &exit) && exit.ExitCode() == 4 || stderr != nil && denied.Match(stderr.prefix)) {
		return errors.Join(err, ErrAccessDenied)
	}
	if err != nil && stderr != nil && stderr.count <= int64(stderr.limit) && !permanent.Match(stderr.prefix) {
		if transient.Match(stderr.prefix) {
			return &transientRead{err}
		}
		if notFound.Match(stderr.prefix) {
			return errors.Join(err, ErrNotFound)
		}
	}
	return err
}
func retryRead[T any](ctx context.Context, call func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var zero T
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		result, err := call(ctx)
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		var again *transientRead
		if !errors.As(err, &again) || attempt >= 2 {
			return result, err
		}
		delay := (250 * time.Millisecond << attempt) + time.Duration(rand.Int64N(int64(250*time.Millisecond)))
		deadline, _ := ctx.Deadline()
		if time.Until(deadline) <= delay {
			return zero, err
		}
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(delay):
		}
	}
}
