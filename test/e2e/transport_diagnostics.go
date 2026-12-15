// DO NOT REMOVE TAGS BELOW. IF ANY NEW TEST FILES ARE CREATED UNDER /test/e2e, PLEASE ADD THESE TAGS TO THEM IN ORDER TO BE EXCLUDED FROM UNIT TESTS.
//go:build osde2e

package osde2etests

// Read diagnostics for the API reads this suite asserts on.
//
// When a read of the operator deployment fails, the assertion alone cannot say
// whether the deployment state was read and is unhealthy or whether it could
// not be read at all. These helpers classify a read result into a small, fixed
// vocabulary and render one line that is safe to emit into the Ginkgo/JUnit
// failure output CI already collects.
//
// Every label describes only what the client call returned. Nothing here
// identifies which component produced a result, attributes a layer or a
// network hop, or claims that a response was or was not received: a context
// deadline can elapse while a response is being read, and a Kubernetes status
// can be produced by something other than the target API server. Only the
// elapsed time, the allowlisted observations, and a plausible numeric API
// status code are reported; no URL, header, identifier, response body or raw
// error text is ever included.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	k8snet "k8s.io/apimachinery/pkg/util/net"
)

// Allowlisted observation labels. An observation is recorded only when the
// client call is known to have produced it. Absent observations record missing
// evidence only and identify no cause.
const (
	obsReadAttempted  = "read-attempted"
	obsStatusReturned = "status-returned"
	obsObjectReturned = "object-returned"
)

// Allowlisted outcome labels for a single read attempt.
const (
	// outcomeStateRead means the client returned the object, so the resulting
	// state is a real observation and can be asserted on.
	outcomeStateRead = "state-read"
	// outcomeKubernetesStatusError means the client returned a typed
	// Kubernetes status error instead of the object.
	outcomeKubernetesStatusError = "kubernetes-status-error"
	// outcomeDeadlineExceeded means the read context deadline was exceeded.
	outcomeDeadlineExceeded = "context-deadline-exceeded"
	// outcomeCanceled means the read context was canceled.
	outcomeCanceled = "context-canceled"
	// outcomeTimeoutReported means the returned error reports itself as a
	// timeout, without saying where or why.
	outcomeTimeoutReported = "timeout-reported"
	// outcomeUnclassifiedError means the returned error matched no classified
	// case. No cause is inferred.
	outcomeUnclassifiedError = "unclassified-error"
)

// outcomeNotes holds the allowlisted sentence rendered for each outcome. Each
// note states only what the client returned.
var outcomeNotes = map[string]string{
	outcomeStateRead:             "the client returned the deployment object",
	outcomeKubernetesStatusError: "the client returned a Kubernetes status error instead of the object, so the deployment state was not read",
	outcomeDeadlineExceeded:      "the read context deadline was exceeded; this can happen at any point in the read",
	outcomeCanceled:              "the read context was canceled; this can happen at any point in the read",
	outcomeTimeoutReported:       "the returned error reports itself as a timeout",
	outcomeUnclassifiedError:     "the returned error matched no classified case and no cause is inferred",
}

// statusNotReported renders the status field when no plausible API status code
// was returned.
const statusNotReported = "not-reported"

// plausibleStatusCode reports whether code is in the range status codes use.
// Anything else is withheld rather than printed as if it were meaningful.
func plausibleStatusCode(code int32) bool {
	return code >= 100 && code <= 599
}

// readResult is an allowlisted, redaction-safe summary of one API read.
type readResult struct {
	// outcome is one of the allowlisted outcome labels.
	outcome string
	// elapsed is how long the read call took.
	elapsed time.Duration
	// observations are the allowlisted observations the call produced.
	observations []string
	// statusCode is the API status code carried by a returned Kubernetes
	// status, or 0 when none was returned.
	statusCode int32
}

// stateRead reports whether the read returned the object. When it is false,
// asserting on the object's state would be asserting on absent evidence.
func (r readResult) stateRead() bool {
	return r.outcome == outcomeStateRead
}

// summary renders the result as a single allowlisted line suitable for Ginkgo
// failure output and the JUnit report CI collects.
func (r readResult) summary() string {
	status := statusNotReported
	if plausibleStatusCode(r.statusCode) {
		status = strconv.Itoa(int(r.statusCode))
	}
	return fmt.Sprintf(
		"read diagnostics: outcome=%s elapsed=%s observed=[%s] api-status-code=%s; %s "+
			"(allowlisted labels describing what the client returned; an absent "+
			"observation is missing evidence, not a cause)",
		r.outcome,
		r.elapsed.Round(time.Millisecond),
		strings.Join(r.observations, " "),
		status,
		outcomeNotes[r.outcome],
	)
}

// classifyReadResult turns the error returned by an API read, plus how long
// that read took, into a readResult. Classification uses typed error
// inspection only, so no error text reaches the output.
//
// Errors joined into a k8s.io/apimachinery utilerrors.Aggregate are out of
// scope: that type deliberately does not implement Unwrap, and the e2e client
// returns API errors unaggregated.
func classifyReadResult(err error, elapsed time.Duration) readResult {
	res := readResult{
		elapsed:      elapsed,
		observations: []string{obsReadAttempted},
	}

	if err == nil {
		res.outcome = outcomeStateRead
		res.observations = append(res.observations, obsObjectReturned)
		return res
	}

	// A typed Kubernetes status is the most specific thing the client can
	// return, so it is classified first even when a context error is also
	// present.
	var statusErr k8serrors.APIStatus
	if errors.As(err, &statusErr) {
		res.outcome = outcomeKubernetesStatusError
		res.observations = append(res.observations, obsStatusReturned)
		res.statusCode = statusErr.Status().Code
		return res
	}

	// Context errors are checked before the timeout check because a context
	// deadline also reports itself as a timeout.
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		res.outcome = outcomeDeadlineExceeded
	case errors.Is(err, context.Canceled):
		res.outcome = outcomeCanceled
	case k8snet.IsTimeout(err):
		res.outcome = outcomeTimeoutReported
	default:
		res.outcome = outcomeUnclassifiedError
	}
	return res
}
