// DO NOT REMOVE TAGS BELOW. IF ANY NEW TEST FILES ARE CREATED UNDER /test/e2e, PLEASE ADD THESE TAGS TO THEM IN ORDER TO BE EXCLUDED FROM UNIT TESTS.
//go:build osde2e

package osde2etests

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// sensitiveText stands in for the URLs, headers, identifiers and raw error
// text a failed read can carry. None of it may reach diagnostic output.
const sensitiveText = "https://api.example.invalid:6443/apis/apps/v1/namespaces/x/deployments/y?trace=zzz999"

// deploymentResource builds representative Kubernetes status errors.
var deploymentResource = schema.GroupResource{Group: "apps", Resource: "deployments"}

// statusErrorWithCode returns a Kubernetes status error carrying code.
func statusErrorWithCode(code int32) error {
	return &k8serrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: code}}
}

func TestClassifyReadResult(t *testing.T) {
	elapsed := 1500 * time.Millisecond

	tests := []struct {
		name          string
		err           error
		wantOutcome   string
		wantObserved  []string
		wantCode      int32
		wantStateRead bool
	}{
		{
			name:          "returned object is a read of the state",
			err:           nil,
			wantOutcome:   outcomeStateRead,
			wantObserved:  []string{obsReadAttempted, obsObjectReturned},
			wantStateRead: true,
		},
		{
			name:         "returned status is not a read of the state",
			err:          k8serrors.NewNotFound(deploymentResource, sensitiveText),
			wantOutcome:  outcomeKubernetesStatusError,
			wantObserved: []string{obsReadAttempted, obsStatusReturned},
			wantCode:     404,
		},
		{
			// A status whose name says "timeout" is still a returned status,
			// not a timeout observed by the client.
			name:         "timeout-named status is still a returned status",
			err:          k8serrors.NewTimeoutError("", 1),
			wantOutcome:  outcomeKubernetesStatusError,
			wantObserved: []string{obsReadAttempted, obsStatusReturned},
			wantCode:     504,
		},
		{
			name:         "wrapped status error is still classified",
			err:          fmt.Errorf("getting deployment %s: %w", sensitiveText, k8serrors.NewForbidden(deploymentResource, "y", errors.New(sensitiveText))),
			wantOutcome:  outcomeKubernetesStatusError,
			wantObserved: []string{obsReadAttempted, obsStatusReturned},
			wantCode:     403,
		},
		{
			// The returned status is the most specific thing the client gave
			// back, so it wins over a context error reported alongside it.
			name:         "status joined with a deadline is classified as a status",
			err:          errors.Join(k8serrors.NewTimeoutError("", 1), context.DeadlineExceeded),
			wantOutcome:  outcomeKubernetesStatusError,
			wantObserved: []string{obsReadAttempted, obsStatusReturned},
			wantCode:     504,
		},
		{
			name:         "status without a code is still a returned status",
			err:          statusErrorWithCode(0),
			wantOutcome:  outcomeKubernetesStatusError,
			wantObserved: []string{obsReadAttempted, obsStatusReturned},
			wantCode:     0,
		},
		{
			name:         "status with an implausible code is still a returned status",
			err:          statusErrorWithCode(700),
			wantOutcome:  outcomeKubernetesStatusError,
			wantObserved: []string{obsReadAttempted, obsStatusReturned},
			wantCode:     700,
		},
		{
			name:         "context deadline is classified as a deadline",
			err:          &url.Error{Op: "Get", URL: sensitiveText, Err: context.DeadlineExceeded},
			wantOutcome:  outcomeDeadlineExceeded,
			wantObserved: []string{obsReadAttempted},
		},
		{
			name:         "context cancellation is classified as a cancellation",
			err:          fmt.Errorf("request to %s failed: %w", sensitiveText, context.Canceled),
			wantOutcome:  outcomeCanceled,
			wantObserved: []string{obsReadAttempted},
		},
		{
			name:         "self-reported timeout is classified as reported only",
			err:          &url.Error{Op: "Get", URL: sensitiveText, Err: &net.DNSError{Name: sensitiveText, IsTimeout: true}},
			wantOutcome:  outcomeTimeoutReported,
			wantObserved: []string{obsReadAttempted},
		},
		{
			name:         "anything else infers no cause",
			err:          &url.Error{Op: "Get", URL: sensitiveText, Err: errors.New("connection reset by peer")},
			wantOutcome:  outcomeUnclassifiedError,
			wantObserved: []string{obsReadAttempted},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyReadResult(tc.err, elapsed)

			if got.outcome != tc.wantOutcome {
				t.Errorf("outcome = %q, want %q", got.outcome, tc.wantOutcome)
			}
			if got.statusCode != tc.wantCode {
				t.Errorf("statusCode = %d, want %d", got.statusCode, tc.wantCode)
			}
			if got.stateRead() != tc.wantStateRead {
				t.Errorf("stateRead() = %t, want %t", got.stateRead(), tc.wantStateRead)
			}
			if got.elapsed != elapsed {
				t.Errorf("elapsed = %s, want %s", got.elapsed, elapsed)
			}
			if strings.Join(got.observations, " ") != strings.Join(tc.wantObserved, " ") {
				t.Errorf("observations = %v, want %v", got.observations, tc.wantObserved)
			}
			if _, ok := outcomeNotes[got.outcome]; !ok {
				t.Errorf("outcome %q has no allowlisted note", got.outcome)
			}
		})
	}
}

// TestSummaryWithholdsImplausibleStatusCodes checks that only a code in the
// range status codes use is printed.
func TestSummaryWithholdsImplausibleStatusCodes(t *testing.T) {
	printed := map[int32]bool{0: false, 99: false, 100: true, 404: true, 599: true, 600: false, 700: false, -1: false}

	for code, want := range printed {
		summary := classifyReadResult(statusErrorWithCode(code), time.Second).summary()
		got := !strings.Contains(summary, "api-status-code="+statusNotReported)
		if got != want {
			t.Errorf("code %d: printed = %t, want %t (summary %q)", code, got, want, summary)
		}
		if want && !strings.Contains(summary, fmt.Sprintf("api-status-code=%d", code)) {
			t.Errorf("code %d: summary %q does not report it", code, summary)
		}
	}
}

// TestSummaryIsRedacted asserts that nothing from a hostile error reaches the
// rendered summary, on every classification path.
func TestSummaryIsRedacted(t *testing.T) {
	errs := []error{
		nil,
		k8serrors.NewNotFound(deploymentResource, sensitiveText),
		k8serrors.NewUnauthorized(sensitiveText),
		&url.Error{Op: "Get", URL: sensitiveText, Err: context.DeadlineExceeded},
		fmt.Errorf("request to %s failed: %w", sensitiveText, context.Canceled),
		&url.Error{Op: "Get", URL: sensitiveText, Err: &net.DNSError{Name: sensitiveText, IsTimeout: true}},
		&url.Error{Op: "Get", URL: sensitiveText, Err: errors.New("x-request-header zzz999: connection reset by peer")},
	}

	// URLs, hosts, ports, paths, query strings, header names, identifiers and
	// raw error text must never appear.
	forbidden := []string{
		"https://", "api.example.invalid", "6443", "/apis/", "trace=", "zzz999",
		"x-request-header", "connection reset", "unauthorized", "lookup",
	}

	for _, err := range errs {
		summary := classifyReadResult(err, 250*time.Millisecond).summary()
		lowered := strings.ToLower(summary)
		for _, frag := range forbidden {
			if strings.Contains(lowered, strings.ToLower(frag)) {
				t.Errorf("summary %q leaked forbidden fragment %q", summary, frag)
			}
		}
		if strings.ContainsAny(summary, "\n\r") {
			t.Errorf("summary %q must be a single line", summary)
		}
	}
}

// TestSummaryIsRepresentative pins the text emitted for the cases CI will most
// often see, and checks that no note claims more than the client returned.
func TestSummaryIsRepresentative(t *testing.T) {
	// Phrasing that would assert a cause, a layer, a hop, an authoring
	// component, or the absence of a response.
	overclaims := []string{
		"before any response", "no response", "api server answered", "the server",
		"network", "transport", "wire", "hop", "connection", "dns", "proxy",
	}

	tests := []struct {
		name    string
		err     error
		elapsed time.Duration
		want    string
	}{
		{
			name:    "state read",
			err:     nil,
			elapsed: 120 * time.Millisecond,
			want: "read diagnostics: outcome=state-read elapsed=120ms " +
				"observed=[read-attempted object-returned] api-status-code=not-reported; " +
				"the client returned the deployment object",
		},
		{
			name:    "kubernetes status error",
			err:     k8serrors.NewNotFound(deploymentResource, "pagerduty-operator"),
			elapsed: 2 * time.Second,
			want: "read diagnostics: outcome=kubernetes-status-error elapsed=2s " +
				"observed=[read-attempted status-returned] api-status-code=404; " +
				"the client returned a Kubernetes status error instead of the object, " +
				"so the deployment state was not read",
		},
		{
			name:    "context deadline exceeded",
			err:     context.DeadlineExceeded,
			elapsed: 10 * time.Second,
			want: "read diagnostics: outcome=context-deadline-exceeded elapsed=10s " +
				"observed=[read-attempted] api-status-code=not-reported; " +
				"the read context deadline was exceeded; this can happen at any point in the read",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			summary := classifyReadResult(tc.err, tc.elapsed).summary()
			if !strings.HasPrefix(summary, tc.want) {
				t.Errorf("summary = %q, want prefix %q", summary, tc.want)
			}
			if !strings.Contains(summary, "an absent observation is missing evidence, not a cause") {
				t.Errorf("summary = %q, want it to state that an absent observation identifies no cause", summary)
			}
		})
	}

	// Every allowlisted note must stay within what the client returned.
	for outcome, note := range outcomeNotes {
		lowered := strings.ToLower(note)
		for _, claim := range overclaims {
			if strings.Contains(lowered, claim) {
				t.Errorf("note for %q overclaims with %q: %q", outcome, claim, note)
			}
		}
	}
}
