// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"errors"
	"net"
	"strings"
)

// replaySafety describes whether a failed attempt can safely be replayed
// against another backend in the chain.
//
//   - safe: the request was not accepted (dial/DNS failure) or the upstream
//     returned a definitive 5xx before any response bytes were committed; a
//     retry cannot duplicate a successful side effect.
//   - ambiguous: the request may have reached the upstream but no response was
//     committed (connection reset, response header timeout). Existing failover
//     still retries these, but the classification is recorded so audits can
//     distinguish them from clearly safe pre-dispatch failures.
//   - unsafe: the client went away or the request's own deadline expired, or
//     the upstream gave a definitive request verdict; retrying elsewhere is
//     pointless or could duplicate work, so the router stops.
type replaySafety string

const (
	replaySafe      replaySafety = "safe"
	replayAmbiguous replaySafety = "ambiguous"
	replayUnsafe    replaySafety = "unsafe"
)

// classifyAttemptFailure classifies a failed backend attempt. upstreamStatus
// is the upstream HTTP status when available (0 for transport errors).
func classifyAttemptFailure(err error, upstreamStatus int, busyTimedOut bool) replaySafety {
	if busyTimedOut {
		return replayUnsafe
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return replayUnsafe
	}
	if upstreamStatus >= 500 {
		// Upstream answered with an error before we committed anything to the
		// client. The inference request was not served; failover is safe.
		return replaySafe
	}
	if err == nil {
		return replaySafe
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		// Connection never established: upstream never saw the request.
		return replaySafe
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return replaySafe
	}
	if strings.Contains(strings.ToLower(err.Error()), "connection refused") {
		return replaySafe
	}
	return replayAmbiguous
}
