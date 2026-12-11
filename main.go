// Command windscribe-ephemeral-port-torrent keeps a forwarded Windscribe port
// configured as a torrent client's listen port, renewing it on expiration.
package main

import (
	"context"
	"log"
	"time"

	"windscribe-ephemeral-port-torrent/config"
	"windscribe-ephemeral-port-torrent/portforward"
	"windscribe-ephemeral-port-torrent/torrent/deluge"
	"windscribe-ephemeral-port-torrent/torrent/gluetun"
	"windscribe-ephemeral-port-torrent/torrent/qbittorrent"
	"windscribe-ephemeral-port-torrent/torrent/transmission"
	"windscribe-ephemeral-port-torrent/windscribe"
)

func main() {
	cfg, err := config.Load(".env")
	if err != nil {
		log.Fatal(err)
	}

	provider := windscribe.New(cfg.WindscribeAuthHash)

	clients := initTorrentClients(cfg)

	trigger := make(chan string, 1)
	go func() {
		trigger <- "initial"
		for name := range trigger {
			nextRun, nextRetry := run(cfg, provider, clients, name)
			var at time.Time
			var next string
			switch {
			case !nextRetry.IsZero():
				at, next = nextRetry, "retry"
			case !nextRun.IsZero():
				at, next = nextRun, "normal"
			default:
				log.Fatal("invalid state, no next retry/run date present")
			}

			delay := max(time.Until(at), 0)
			log.Printf("Next %s scheduled for %s (in %s)", next, at.Format(time.RFC3339), delay.Round(time.Second))
			time.AfterFunc(delay, func() { trigger <- next })
		}
	}()

	select {}
}

// initTorrentClients builds a client for every torrent application that has
// credentials configured. Gluetun comes first so that a VPN restart happens
// before the torrent clients are updated. Connections are established lazily so
// an unreachable client does not prevent the others from being updated.
func initTorrentClients(cfg *config.Config) []portforward.TorrentClient {
	var clients []portforward.TorrentClient

	if cfg.HasGluetun() {
		clients = append(clients, newLazyTorrentClient("gluetun", func() (portforward.TorrentClient, error) {
			return gluetun.New(context.Background(), cfg.GluetunURL, cfg.GluetunAPIKey, cfg.GluetunRestart)
		}))
	}

	if cfg.HasDeluge() {
		clients = append(clients, newLazyTorrentClient("deluge", func() (portforward.TorrentClient, error) {
			return deluge.New(context.Background(), cfg.DelugeURL, cfg.DelugePassword, cfg.DelugeHostID)
		}))
	}

	if cfg.HasQBittorrent() {
		clients = append(clients, newLazyTorrentClient("qbittorrent", func() (portforward.TorrentClient, error) {
			return qbittorrent.New(context.Background(), cfg.QBittorrentURL, cfg.QBittorrentAPIKey)
		}))
	}

	if cfg.HasTransmission() {
		clients = append(clients, newLazyTorrentClient("transmission", func() (portforward.TorrentClient, error) {
			return transmission.New(context.Background(), cfg.TransmissionURL, cfg.TransmissionUsername, cfg.TransmissionPassword)
		}))
	}

	return clients
}

// run performs a single update pass and reports when the following run or
// retry should happen. A retry always takes priority over a regular run.
func run(cfg *config.Config, provider portforward.PortProvider, clients []portforward.TorrentClient, trigger string) (time.Time, time.Time) {
	log.Printf("starting update, trigger type: %s", trigger)

	var nextRun time.Time
	var nextRetry time.Time
	var portInfo *portforward.Port

	// retryAt keeps the earliest retry so a slow-failing client does not delay
	// retries for clients that already failed.
	retryAt := func(at time.Time) {
		if nextRetry.IsZero() || at.Before(nextRetry) {
			nextRetry = at
		}
	}

	port, err := provider.UpdatePort()
	if err != nil {
		log.Printf("Windscribe update failed: %v", err)
		retryAt(time.Now().Add(cfg.WindscribeRetryDelay))
		if cached, e := provider.GetPort(); e == nil {
			portInfo = cached
		}
	} else {
		portInfo = &port
		nextRun = port.Expires.Add(cfg.WindscribeExtraDelay)
	}

	for _, torrent := range clients {
		name := torrent.Name()

		currentPort, err := torrent.GetPort()
		if err != nil {
			log.Printf("%s update failed: %v", name, err)
			retryAt(time.Now().Add(cfg.TorrentRetryDelay))
			continue
		}

		if portInfo == nil {
			log.Printf("Windscribe port is unknown, %s port is %d", name, currentPort)
			continue
		}

		if currentPort == portInfo.Port {
			log.Printf("%s port (%d) already matches windscribe port", name, currentPort)
			continue
		}

		log.Printf("%s port (%d) does not match windscribe port (%d)", name, currentPort, portInfo.Port)
		if err := torrent.SetPort(portInfo.Port); err != nil {
			log.Printf("%s update failed: %v", name, err)
			retryAt(time.Now().Add(cfg.TorrentRetryDelay))
			continue
		}

		if currentPort, err = torrent.GetPort(); err != nil || currentPort != portInfo.Port {
			log.Printf("Unable to set %s port! Current %s port: %d", name, name, currentPort)
			retryAt(time.Now().Add(cfg.TorrentRetryDelay))
			continue
		}
		log.Printf("%s port updated", name)
	}

	return nextRun, nextRetry
}
