// Command minimal-zone runs TickFire's example game: a flat arena of moving
// dots over the framework's UDP protocol. It is intentionally tiny — the
// Eldmark adapter in eldmark-online is the production-shaped consumer.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
	"github.com/tangfire/tickfire/zone"
)

// devVerifier accepts dev-only tickets of the form "dev:<characterName>".
// Real deployments (Eldmark Online) plug in an HMAC verifier instead.
type devVerifier struct{ zoneID string }

func (v devVerifier) Verify(ticket string, _ time.Time) (zone.Identity, uint8, error) {
	name, ok := strings.CutPrefix(ticket, "dev:")
	if !ok || name == "" || strings.ContainsAny(name, "|") {
		return zone.Identity{}, protocol.RejectBadTicket, errors.New("dev ticket must be dev:<name>")
	}
	return zone.Identity{
		UserID: "dev-" + name, CharacterID: "dev-" + name,
		CharacterName: name, ZoneID: v.zoneID,
	}, 0, nil
}

func main() {
	addr := flag.String("addr", "127.0.0.1:24702", "UDP listen address")
	zoneID := flag.String("zone", "minimal", "zone id")
	tickRate := flag.Int("tickrate", 60, "simulation ticks per second")
	metricsAddr := flag.String("metrics", "127.0.0.1:24703", "HTTP metrics address (empty to disable)")
	flag.Parse()

	tx, err := transport.ListenUDP(*addr)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	metrics := zone.NewMetrics()
	actor := zone.NewActor(zone.Config{
		ZoneID:   *zoneID,
		TickRate: *tickRate,
		Verifier: devVerifier{zoneID: *zoneID},
		Metrics:  metrics,
	}, NewMoverGame(), tx)

	// Runner owns the zone goroutines: Stop signals, closes the transport
	// (waking the reader) and joins both before main returns.
	runner := zone.Start(tx, actor)

	if *metricsAddr != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
			rep := metrics.Snapshot(time.Second / time.Duration(*tickRate))
			fmt.Fprintf(w, "tickfire_zone_ticks %d\n", rep.Ticks)
			fmt.Fprintf(w, "tickfire_zone_tick_p99_us %d\n", rep.TickP99.Microseconds())
			fmt.Fprintf(w, "tickfire_zone_sessions %d\n", rep.Sessions)
			fmt.Fprintf(w, "tickfire_zone_snapshots_sent %d\n", rep.SnapshotsSent)
		})
		go func() { _ = http.ListenAndServe(*metricsAddr, mux) }()
	}

	fmt.Printf("minimal-zone listening on %s (zone=%s, tickrate=%d)\n", *addr, *zoneID, *tickRate)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	runner.Stop()
}
