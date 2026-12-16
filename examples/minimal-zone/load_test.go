package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
	"github.com/tangfire/tickfire/zone"
)

// Load harness flags (contract section 9: benchmark at 30 and 60 Hz with
// 60 Hz input bots, full-window percentiles, zero samples separated).
var (
	loadClients  = flag.Int("load-clients", 24, "bots per tick-rate run")
	loadDuration = flag.Duration("load-duration", 10*time.Second, "measured window per rate")
	loadWarmup   = flag.Duration("load-warmup", 3*time.Second, "warm-up before the window")
	loadDir      = flag.String("load-report-dir", "../../test-results/load",
		"directory for minimal_30hz.json / minimal_60hz.json (empty to skip)")
)

type loadReport struct {
	Timestamp  string  `json:"timestamp"`
	GoVersion  string  `json:"go_version"`
	GOMAXPROCS int     `json:"gomaxprocs"`
	NumCPU     int     `json:"num_cpu"`
	OS         string  `json:"os"`
	Arch       string  `json:"arch"`
	TickRate   int     `json:"tick_rate_hz"`
	Clients    int     `json:"clients"`
	DurationS  float64 `json:"duration_s"`
	WarmupS    float64 `json:"warmup_s"`

	TickPercentiles struct {
		Method       string `json:"method"`
		RingCapacity int    `json:"ring_capacity"`
		Samples      uint64 `json:"samples"`
		P50Us        int64  `json:"p50_us"`
		P95Us        int64  `json:"p95_us"`
		P99Us        int64  `json:"p99_us"`
		MaxUs        int64  `json:"max_us"`
	} `json:"tick_percentiles"`

	Window struct {
		Ticks               uint64  `json:"ticks"`
		ZeroSamples         uint64  `json:"zero_samples"`
		OverBudget          uint64  `json:"over_budget"`
		OverBudgetPerMille  float64 `json:"over_budget_per_mille"`
		OverBudgetWindow    string  `json:"over_budget_window"`
		LagResets           uint64  `json:"lag_resets"`
		SnapshotsSent       uint64  `json:"snapshots_sent"`
		SnapshotHzPerClient float64 `json:"snapshot_hz_per_client"`
		EventsSent          uint64  `json:"events_sent"`
		InputsAccepted      uint64  `json:"inputs_accepted"`
		InputsRejected      uint64  `json:"inputs_rejected"`
		InputOverwrites     uint64  `json:"input_mailbox_overwrites"`
		BatchesSent         uint64  `json:"bot_batches_sent"`
		BatchesPerClientHz  float64 `json:"bot_batches_per_client_hz"`
	} `json:"window"`

	Network struct {
		Note       string `json:"note"`
		BytesIn    uint64 `json:"bytes_in"`
		BytesOut   uint64 `json:"bytes_out"`
		PacketsIn  uint64 `json:"packets_in"`
		PacketsOut uint64 `json:"packets_out"`
	} `json:"network"`

	Sessions   int    `json:"sessions"`
	BotsFailed uint64 `json:"bot_failed_batches"`
}

// loadBotLoop drives one minimal-zone bot at the real client cadence: one
// input batch per physics tick (~60 Hz) numbered from a local tick with a
// lead guard, plus automatic event acks.
func loadBotLoop(b *bot, idx int, deadline time.Time, batches, failed *atomic.Uint64) {
	prevTick := uint32(0)
	var nextTick uint32
	ackCursor := 0
	moveY := int8(127)
	if idx%2 == 1 {
		moveY = -127
	}
	for time.Now().Before(deadline) {
		b.mu.Lock()
		n := len(b.snapshots)
		var snapTick uint32
		if n > 0 {
			snapTick = b.snapshots[n-1].ServerTick
		}
		// Per-event ACK: ack EVERY arrival not acked yet — each ack
		// removes exactly that seq server-side, and acking only the newest
		// seq leaves the rest on the retransmit rotation forever.
		var ackSeqs []uint32
		if m := len(b.events); m > ackCursor {
			for i := ackCursor; i < m; i++ {
				ackSeqs = append(ackSeqs, b.events[i].Seq)
			}
			ackCursor = m
		}
		b.mu.Unlock()
		for _, seq := range ackSeqs {
			if data, err := protocol.EncodeEventAck(b.nextHeader(protocol.MsgEventAck),
				protocol.EventAck{Seq: seq}); err == nil {
				_ = b.send(data)
			}
		}
		if snapTick == 0 {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		if nextTick == 0 {
			nextTick = snapTick + 8
		}
		if nextTick > snapTick+25 {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		tick := nextTick
		nextTick++
		inputs := []protocol.Input{{Tick: tick, MoveY: moveY}}
		if prevTick > 0 && prevTick < tick {
			inputs = append([]protocol.Input{{Tick: prevTick, MoveY: moveY}}, inputs...)
		}
		data, err := protocol.EncodeInputBatch(b.nextHeader(protocol.MsgInputBatch),
			protocol.InputBatch{Inputs: inputs})
		if err != nil {
			failed.Add(1)
			return
		}
		if err := b.send(data); err != nil {
			failed.Add(1)
			return
		}
		batches.Add(1)
		prevTick = tick
		time.Sleep(16 * time.Millisecond)
	}
}

// TestLoadTickRates runs the same load profile at 30 and 60 Hz (contract
// section 9) and writes one JSON report per rate with full-window
// percentiles, sample counts and zero samples separated.
func TestLoadTickRates(t *testing.T) {
	for _, rate := range []int{30, 60} {
		t.Run(fmt.Sprintf("rate=%d", rate), func(t *testing.T) {
			runLoadAtRate(t, rate)
		})
	}
}

func runLoadAtRate(t *testing.T, rate int) {
	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	metrics := zone.NewMetrics()
	actor := zone.NewActor(zone.Config{
		ZoneID:   fmt.Sprintf("load%d", rate),
		TickRate: rate,
		Verifier: devVerifier{zoneID: fmt.Sprintf("load%d", rate)},
		Metrics:  metrics,
	}, NewMoverGame(), tx)
	runner := zone.Start(tx, actor)
	t.Cleanup(runner.Stop)

	// Ramp: join every bot.
	rampStart := time.Now()
	bots := make([]*bot, 0, *loadClients)
	for i := 0; i < *loadClients; i++ {
		b := newBot(t, tx.LocalAddr())
		if err := b.auth(fmt.Sprintf("dev:load%02d", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := b.waitWelcome(2 * time.Second); err != nil {
			t.Fatalf("bot %d welcome: %v", i, err)
		}
		data, err := protocol.EncodeReady(b.nextHeader(protocol.MsgReady))
		if err != nil {
			t.Fatal(err)
		}
		if err := b.send(data); err != nil {
			t.Fatal(err)
		}
		if _, err := b.waitEvent(protocol.EventSpawn, 2*time.Second); err != nil {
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
	deadline := time.Now().Add(*loadWarmup + *loadDuration)
	for i, b := range bots {
		wg.Add(1)
		go func(i int, b *bot) {
			defer wg.Done()
			loadBotLoop(b, i, deadline, &batches, &failed)
		}(i, b)
	}

	// Warm-up, then size the percentile ring to the window so the report is
	// full-window (not tail-only) statistics.
	time.Sleep(*loadWarmup)
	repWarm := metrics.Snapshot(16 * time.Millisecond)
	windowSec := loadDuration.Seconds()
	ringCap := int(windowSec*float64(rate)*1.1) + 64
	metrics.SetTickWindow(ringCap)
	rep0 := metrics.Snapshot(16 * time.Millisecond)
	txStats0 := tx.Stats()
	batchesAtStart := batches.Load()

	wg.Wait()
	rep1 := metrics.Snapshot(16 * time.Millisecond)
	txStats1 := tx.Stats()
	batchesWindow := batches.Load() - batchesAtStart

	winTicks := rep1.Ticks - rep0.Ticks
	winZero := rep1.TickZeroSamples - rep0.TickZeroSamples
	winOver := rep1.TicksOverBudget - rep0.TicksOverBudget
	winSnaps := rep1.SnapshotsSent - rep0.SnapshotsSent

	// Sanity: cadence and traffic.
	snapHz := float64(winSnaps) / windowSec / float64(*loadClients)
	wantSnapHz := float64(rate) / 2 // one snapshot every 2 ticks
	if snapHz < wantSnapHz*0.8 || snapHz > wantSnapHz*1.2 {
		t.Errorf("snapshot rate = %.1f Hz/client, want ~%.0f", snapHz, wantSnapHz)
	}
	if batchesWindow == 0 || failed.Load() > 0 {
		t.Errorf("input traffic: window=%d failed=%d", batchesWindow, failed.Load())
	}
	if rep1.Sessions != *loadClients {
		t.Errorf("sessions = %d, want %d", rep1.Sessions, *loadClients)
	}
	wantSamples := winTicks - winZero
	if rep1.TickSamples+2 < wantSamples || rep1.TickSamples > wantSamples+2 {
		t.Errorf("percentile samples = %d, want %d (full window)", rep1.TickSamples, wantSamples)
	}

	var out loadReport
	out.Timestamp = time.Now().UTC().Format(time.RFC3339)
	out.GoVersion = runtime.Version()
	out.GOMAXPROCS = runtime.GOMAXPROCS(0)
	out.NumCPU = runtime.NumCPU()
	out.OS = runtime.GOOS
	out.Arch = runtime.GOARCH
	out.TickRate = rate
	out.Clients = *loadClients
	out.DurationS = windowSec
	out.WarmupS = loadWarmup.Seconds()
	out.TickPercentiles.Method = "exact sort of all non-zero tick durations in the window " +
		"(ring pre-sized via SetTickWindow; index = n*p/100)"
	out.TickPercentiles.RingCapacity = ringCap
	out.TickPercentiles.Samples = rep1.TickSamples
	out.TickPercentiles.P50Us = rep1.TickP50.Microseconds()
	out.TickPercentiles.P95Us = rep1.TickP95.Microseconds()
	out.TickPercentiles.P99Us = rep1.TickP99.Microseconds()
	out.TickPercentiles.MaxUs = rep1.TickMax.Microseconds()
	out.Window.Ticks = winTicks
	out.Window.ZeroSamples = winZero
	out.Window.OverBudget = winOver
	if winTicks > 0 {
		out.Window.OverBudgetPerMille = float64(winOver) / float64(winTicks) * 1000
	}
	out.Window.OverBudgetWindow = "ObserveTick counter diff rep0->rep1 over the measured window"
	out.Window.LagResets = rep1.LagResets - rep0.LagResets
	out.Window.SnapshotsSent = winSnaps
	out.Window.SnapshotHzPerClient = snapHz
	out.Window.EventsSent = rep1.EventsSent - rep0.EventsSent
	out.Window.InputsAccepted = rep1.InputsAccepted - rep0.InputsAccepted
	out.Window.InputsRejected = rep1.InputsRejected - rep0.InputsRejected
	out.Window.InputOverwrites = rep1.InputMailboxOverwrites - rep0.InputMailboxOverwrites
	out.Window.BatchesSent = batchesWindow
	out.Window.BatchesPerClientHz = float64(batchesWindow) / windowSec / float64(*loadClients)
	out.Network.Note = "cumulative since process start (includes ramp and warm-up)"
	out.Network.BytesIn = txStats1.BytesIn - txStats0.BytesIn
	out.Network.BytesOut = txStats1.BytesOut - txStats0.BytesOut
	out.Network.PacketsIn = txStats1.PacketsIn - txStats0.PacketsIn
	out.Network.PacketsOut = txStats1.PacketsOut - txStats0.PacketsOut
	out.Sessions = rep1.Sessions
	out.BotsFailed = failed.Load()
	_ = repWarm

	t.Logf("rate=%dHz %d clients × %.0fs (warmup %.0fs, ramp %.1fs): "+
		"p50/p95/p99/max=%d/%d/%d/%dµs over %d samples (cap %d); window ticks=%d zero=%d over=%d lag=%d; "+
		"snap %.1f Hz/client, batches %.1f/s/client, net in/out %.1f/%.1f MB",
		rate, out.Clients, out.DurationS, out.WarmupS, ramp.Seconds(),
		out.TickPercentiles.P50Us, out.TickPercentiles.P95Us,
		out.TickPercentiles.P99Us, out.TickPercentiles.MaxUs,
		out.TickPercentiles.Samples, out.TickPercentiles.RingCapacity,
		out.Window.Ticks, out.Window.ZeroSamples, out.Window.OverBudget, out.Window.LagResets,
		out.Window.SnapshotHzPerClient, out.Window.BatchesPerClientHz,
		float64(out.Network.BytesIn)/1e6, float64(out.Network.BytesOut)/1e6)

	if *loadDir != "" {
		if err := os.MkdirAll(*loadDir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(*loadDir, fmt.Sprintf("minimal_%dhz.json", rate))
		raw, err := json.MarshalIndent(out, "", "\t")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatalf("write report: %v", err)
		}
		t.Logf("load report: %s", path)
	}
}
