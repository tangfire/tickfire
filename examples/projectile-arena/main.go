// Command projectile-arena runs TickFire's third example: a server-authoritative
// projectile duel on a flat square, built only on the public zone APIs.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
	"github.com/tangfire/tickfire/zone"
)

// devVerifier accepts dev-only tickets of the form "dev:<name>" (the same
// development scheme as examples/minimal-zone; real deployments plug in an
// HMAC verifier like Eldmark Online's).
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
	addr := flag.String("addr", "127.0.0.1:24705", "UDP listen address")
	zoneID := flag.String("zone", "arena", "zone id")
	tickRate := flag.Int("tickrate", 60, "simulation ticks per second")
	flag.Parse()

	// The zone runs through zone.Start/Runner: Stop joins the actor and
	// reader goroutines and releases the port on shutdown.
	tx, err := transport.ListenUDP(*addr)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	actor := zone.NewActor(zone.Config{
		ZoneID:   *zoneID,
		TickRate: *tickRate,
		Verifier: devVerifier{zoneID: *zoneID},
	}, NewProjectileGame(), tx)
	runner := zone.Start(tx, actor)

	fmt.Printf("projectile-arena listening on %s (zone=%s, tickrate=%d)\n",
		*addr, *zoneID, *tickRate)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	runner.Stop()
	fmt.Println("projectile-arena stopped")
}
