package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
	"github.com/tangfire/tickfire/zone"
)

// replicationReport is the JSON evidence for the M6-1B audit's 64-client
// requirement: with 64 sessions every snapshot carries 63 entity records,
// which exceeds MaxSnapshotEntities (55), so each frame must shard into
// two MsgSnapshotPart datagrams and reassemble per client without losing,
// duplicating or reordering records.
type replicationReport struct {
	Timestamp string  `json:"timestamp"`
	Clients   int     `json:"clients"`
	TickRate  int     `json:"tick_rate_hz"`
	DurationS float64 `json:"duration_s"`

	ExpectedRecords int `json:"expected_records_per_frame"` // sessions-1
	Frames          struct {
		Total            int     `json:"total"`
		WithFullRecords  int     `json:"with_full_records"`
		FullRecordsShare float64 `json:"full_records_share"`
		Sharded          int     `json:"sharded_two_parts"`
		ShardedShare     float64 `json:"sharded_share_of_full"`
		MinParts         int     `json:"min_parts"`
		MaxParts         int     `json:"max_parts"`
	} `json:"frames"`

	// PerClientRecords is the distribution across clients of each client's
	// total received records over the run (fairness: no client degrades).
	PerClientRecords struct {
		Min  int `json:"min"`
		P50  int `json:"p50"`
		P95  int `json:"p95"`
		Max  int `json:"max"`
		Span int `json:"span"` // max-min
	} `json:"per_client_records"`

	// WireBytes are per-frame totals (all parts of the frame summed).
	WireBytes struct {
		P50 int `json:"p50"`
		P95 int `json:"p95"`
		Max int `json:"max"`
	} `json:"wire_bytes_per_frame"`

	Assembler struct {
		CompletedFrames uint64 `json:"completed_frames"`
		MissingParts    uint64 `json:"missing_parts"`
		EvictedFrames   uint64 `json:"evicted_frames"`
		DuplicateParts  uint64 `json:"duplicate_parts"`
		StaleDrops      uint64 `json:"stale_drops"`
	} `json:"assembler"`

	Events struct {
		SentByZone uint64 `json:"sent_by_zone"`
		Reorders   int    `json:"client_reorders_total"`
		Duplicates int    `json:"client_duplicates_total"`
	} `json:"events"`
}

// TestLoadReplication64 runs the 64-session replication stress: every bot
// feeds a protocol.SnapshotAssembler from its receive loop (the same
// assembler the GDScript client uses) and the report proves per-client
// record integrity across the sharded frames.
func TestLoadReplication64(t *testing.T) {
	if testing.Short() {
		t.Skip("replication stress is a long test")
	}
	const (
		clients = 64
		rate    = 60
	)
	warmup := 3 * time.Second
	window := 10 * time.Second

	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	metrics := zone.NewMetrics()
	actor := zone.NewActor(zone.Config{
		ZoneID:      "rep64",
		TickRate:    rate,
		MaxSessions: clients,
		Verifier:    devVerifier{zoneID: "rep64"},
		Metrics:     metrics,
	}, NewMoverGame(), tx)
	runner := zone.Start(tx, actor)
	t.Cleanup(runner.Stop)

	rampStart := time.Now()
	bots := make([]*bot, 0, clients)
	for i := 0; i < clients; i++ {
		// autoAck: the receive loop acks every event arrival from the
		// first join, so the ramp's SPAWN burst is never left on the
		// server's retransmit rotation (which would churn duplicates
		// before any input loop exists to ack).
		b := newBotMode(t, tx.LocalAddr(), true)
		if err := b.auth(fmt.Sprintf("dev:rep%02d", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := b.waitWelcome(3 * time.Second); err != nil {
			t.Fatalf("bot %d welcome: %v", i, err)
		}
		data, err := protocol.EncodeReady(b.nextHeader(protocol.MsgReady))
		if err != nil {
			t.Fatal(err)
		}
		if err := b.send(data); err != nil {
			t.Fatal(err)
		}
		if _, err := b.waitEvent(protocol.EventSpawn, 3*time.Second); err != nil {
			t.Fatalf("bot %d spawn: %v", i, err)
		}
		bots = append(bots, b)
	}
	ramp := time.Since(rampStart)

	var (
		wg      sync.WaitGroup
		batches atomic.Uint64
		failed  atomic.Uint64
	)
	deadline := time.Now().Add(warmup + window)
	for i, b := range bots {
		wg.Add(1)
		go func(i int, b *bot) {
			defer wg.Done()
			loadBotLoop(b, i, deadline, &batches, &failed)
		}(i, b)
	}

	time.Sleep(warmup)
	rep0 := metrics.Snapshot(16 * time.Millisecond)
	batchesAtStart := batches.Load()
	wg.Wait()
	rep1 := metrics.Snapshot(16 * time.Millisecond)
	batchesWindow := batches.Load() - batchesAtStart

	windowSec := window.Seconds()
	winSnaps := rep1.SnapshotsSent - rep0.SnapshotsSent
	snapHz := float64(winSnaps) / windowSec / float64(clients)
	if snapHz < (float64(rate)/2)*0.8 || snapHz > (float64(rate)/2)*1.2 {
		t.Errorf("snapshot rate = %.1f Hz/client, want ~%.0f", snapHz, float64(rate)/2)
	}
	if batchesWindow == 0 || failed.Load() > 0 {
		t.Errorf("input traffic: window=%d failed=%d", batchesWindow, failed.Load())
	}
	if rep1.Sessions != clients {
		t.Errorf("sessions = %d, want %d", rep1.Sessions, clients)
	}

	// Collect per-client assembly statistics.
	expected := clients - 1
	var (
		frameTotal   int
		frameFull    int
		frameSharded int
		minParts     = 1 << 30
		maxParts     int
		perClient    []int
		allBytes     []int
		asmCompleted uint64
		asmMissing   uint64
		asmEvicted   uint64
		asmDup       uint64
		asmStale     uint64
		reorders     int
		duplicates   int
	)
	for _, b := range bots {
		b.mu.Lock()
		total := 0
		for _, fs := range b.frameStats {
			frameTotal++
			total += fs.Records
			allBytes = append(allBytes, fs.Bytes)
			if fs.Parts < minParts {
				minParts = fs.Parts
			}
			if fs.Parts > maxParts {
				maxParts = fs.Parts
			}
			if fs.Records == expected {
				frameFull++
				if fs.Parts == 2 {
					frameSharded++
				}
			}
		}
		perClient = append(perClient, total)
		asmCompleted += b.asm.CompletedFrames
		asmMissing += b.asm.MissingParts
		asmEvicted += b.asm.EvictedFrames
		asmDup += b.asm.DuplicateParts
		asmStale += b.asm.StaleDrops
		reorders += b.reorders
		duplicates += b.duplicates
		b.mu.Unlock()
	}
	if frameTotal == 0 {
		t.Fatal("no snapshot frames were assembled by any client")
	}

	sort.Ints(perClient)
	sort.Ints(allBytes)
	pct := func(sorted []int, p float64) int {
		if len(sorted) == 0 {
			return 0
		}
		i := int(float64(len(sorted)-1) * p)
		return sorted[i]
	}

	// Integrity assertions: full-record frames must be sharded in two
	// parts, no client may fall behind the pack, and the assembler must
	// not have lost frames on loopback.
	if frameFull == 0 {
		t.Errorf("no frame carried the full %d records", expected)
	}
	if frameSharded != frameFull {
		t.Errorf("full-record frames sharded = %d, want %d (every >55 frame must split)",
			frameSharded, frameFull)
	}
	if maxParts > 2 {
		t.Errorf("max parts per frame = %d, want <=2 for %d records", maxParts, expected)
	}
	span := perClient[len(perClient)-1] - perClient[0]
	median := pct(perClient, 0.5)
	if median > 0 && span > median/10 {
		t.Errorf("per-client records span = %d (min %d, max %d): a client degraded",
			span, perClient[0], perClient[len(perClient)-1])
	}
	if asmMissing > 0 {
		t.Errorf("assembler missing parts = %d on loopback", asmMissing)
	}
	if frameFull > 0 && float64(asmEvicted) > 0.02*float64(frameTotal) {
		t.Errorf("evicted frames = %d of %d (>2%%)", asmEvicted, frameTotal)
	}

	var out replicationReport
	out.Timestamp = time.Now().UTC().Format(time.RFC3339)
	out.Clients = clients
	out.TickRate = rate
	out.DurationS = windowSec
	out.ExpectedRecords = expected
	out.Frames.Total = frameTotal
	out.Frames.WithFullRecords = frameFull
	out.Frames.FullRecordsShare = float64(frameFull) / float64(frameTotal)
	out.Frames.Sharded = frameSharded
	if frameFull > 0 {
		out.Frames.ShardedShare = float64(frameSharded) / float64(frameFull)
	}
	out.Frames.MinParts = minParts
	out.Frames.MaxParts = maxParts
	out.PerClientRecords.Min = perClient[0]
	out.PerClientRecords.P50 = median
	out.PerClientRecords.P95 = pct(perClient, 0.95)
	out.PerClientRecords.Max = perClient[len(perClient)-1]
	out.PerClientRecords.Span = span
	out.WireBytes.P50 = pct(allBytes, 0.5)
	out.WireBytes.P95 = pct(allBytes, 0.95)
	out.WireBytes.Max = allBytes[len(allBytes)-1]
	out.Assembler.CompletedFrames = asmCompleted
	out.Assembler.MissingParts = asmMissing
	out.Assembler.EvictedFrames = asmEvicted
	out.Assembler.DuplicateParts = asmDup
	out.Assembler.StaleDrops = asmStale
	out.Events.SentByZone = rep1.EventsSent - rep0.EventsSent
	out.Events.Reorders = reorders
	out.Events.Duplicates = duplicates

	t.Logf("replication64: %d clients × %.0fs (ramp %.1fs): frames=%d full=%d (%.0f%%) "+
		"sharded2=%d; per-client records min/p50/p95/max=%d/%d/%d/%d span=%d; "+
		"frame bytes p50/p95/max=%d/%d/%d; assembler done=%d missing=%d evicted=%d dup=%d; "+
		"events sent=%d reorders=%d dups=%d",
		clients, windowSec, ramp.Seconds(),
		frameTotal, frameFull, out.Frames.FullRecordsShare*100, frameSharded,
		out.PerClientRecords.Min, out.PerClientRecords.P50, out.PerClientRecords.P95,
		out.PerClientRecords.Max, span,
		out.WireBytes.P50, out.WireBytes.P95, out.WireBytes.Max,
		asmCompleted, asmMissing, asmEvicted, asmDup,
		out.Events.SentByZone, reorders, duplicates)

	if *loadDir != "" {
		if err := os.MkdirAll(*loadDir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(*loadDir, "replication64.json")
		raw, err := json.MarshalIndent(out, "", "\t")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatalf("write report: %v", err)
		}
		t.Logf("replication report: %s", path)
	}
}
