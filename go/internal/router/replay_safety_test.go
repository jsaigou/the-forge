// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
)

func TestClassifyAttemptFailure(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		status  int
		timeout bool
		want    replaySafety
	}{
		{"busy wait timeout is unsafe to retry", nil, 0, true, replayUnsafe},
		{"client canceled is unsafe", context.Canceled, 0, false, replayUnsafe},
		{"deadline exceeded is unsafe", context.DeadlineExceeded, 0, false, replayUnsafe},
		{"upstream 5xx before commit is safe to fail over", nil, 503, false, replaySafe},
		{"dial error never reached upstream", &net.OpError{Op: "dial", Err: errors.New("connect: connection refused")}, 0, false, replaySafe},
		{"dns error never reached upstream", &net.DNSError{Err: "no such host", Name: "bad.invalid"}, 0, false, replaySafe},
		{"connection refused text is safe", errors.New("dial tcp: connection refused"), 0, false, replaySafe},
		{"reset after dispatch is ambiguous", errors.New("read tcp: connection reset by peer"), 0, false, replayAmbiguous},
		{"unexpected eof after dispatch is ambiguous", io.ErrUnexpectedEOF, 0, false, replayAmbiguous},
		{"nil error is safe", nil, 0, false, replaySafe},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyAttemptFailure(tc.err, tc.status, tc.timeout); got != tc.want {
				t.Fatalf("classifyAttemptFailure(%v, %d, %v) = %q, want %q", tc.err, tc.status, tc.timeout, got, tc.want)
			}
		})
	}
}
