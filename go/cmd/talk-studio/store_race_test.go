// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"sync"
	"testing"
)

// Both streams upload at once; neither append may lose the other's byte count in meta.json.
func TestConcurrentAppendsKeepBothStreamsAndAudioReadsBack(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.NewRecording("m", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	const n = 50
	var wg sync.WaitGroup
	for _, stream := range []string{"user", "model"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range n {
				if _, err := st.AppendAudio(r.ID, stream, int64(2*i), []byte{1, 2}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	got, err := st.Recording(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.UserB != 2*n || got.ModelB != 2*n {
		t.Fatalf("byte counts user=%d model=%d, want %d each", got.UserB, got.ModelB, 2*n)
	}
	rd, size, err := st.OpenAudio(r.ID, "user")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rd.Close() }()
	all, err := io.ReadAll(rd)
	if err != nil || int64(len(all)) != size || size != wavHeaderBytes+2*n || string(all[:4]) != "RIFF" || all[wavHeaderBytes] != 1 {
		t.Fatalf("read %d of %d bytes, err %v", len(all), size, err)
	}
	// A range request that starts inside the header and ends inside the audio.
	if _, err := rd.Seek(wavHeaderBytes-2, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	part := make([]byte, 4)
	if _, err := io.ReadFull(rd, part); err != nil || string(part) != string(all[wavHeaderBytes-2:wavHeaderBytes+2]) {
		t.Fatalf("range read %v, err %v", part, err)
	}
}
