// SPDX-License-Identifier: Apache-2.0

package hfdownload

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"
)

// Close is what lets a test (or a shutdown) rely on nothing still writing to the store, the models directory or the log: it cancels
// the download worker and the enrichment goroutine, waits for both, and refuses later starts.
func TestCloseStopsAndWaitsForBackgroundWork(t *testing.T) {
	// Every request hangs until the client gives up, so both goroutines are mid-request when Close is called.
	reached := make(chan struct{}, 16)
	svc, _, _ := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case reached <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	})
	var mu sync.Mutex
	closed, lateLogs := false, 0
	svc.d.Logf = func(string, ...any) {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			lateLogs++
		}
	}

	jobID, err := svc.ProposeJob(context.Background(), CreateJobRequest{
		Repo: "testorg/hangs", Files: []PreflightFile{{Filename: "hangs-Q4_K_M.gguf", SizeBytes: 64}},
	})
	if err != nil {
		t.Fatalf("ProposeJob: %v", err)
	}
	// ProposeJob's own preflight may call the server; only requests made after the start count.
	for len(reached) > 0 {
		<-reached
	}
	if err := svc.ApproveJob(context.Background(), jobID); err != nil {
		t.Fatalf("ApproveJob: %v", err)
	}
	for i := 0; i < 2; i++ { // the download and the model card
		select {
		case <-reached:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of the 2 background requests arrived", i)
		}
	}

	done := make(chan struct{})
	go func() {
		svc.Close()
		mu.Lock()
		closed = true
		mu.Unlock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return: background work was not cancelled")
	}

	if svc.isRunning(jobID) {
		t.Error("job still has a live worker after Close")
	}
	job, err := svc.Get(context.Background(), jobID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if job.State != "paused" {
		t.Errorf("state after Close = %q, want paused (resumable)", job.State)
	}
	svc.Start(jobID)
	if svc.isRunning(jobID) {
		t.Error("Start after Close launched a worker")
	}
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if lateLogs != 0 {
		t.Errorf("%d log lines arrived after Close returned", lateLogs)
	}
}
