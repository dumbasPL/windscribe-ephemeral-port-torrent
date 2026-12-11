package main

import (
	"sync"

	"windscribe-ephemeral-port-torrent/portforward"
)

// lazyTorrentClient defers connecting to a torrent client until the first use
// and drops the connection after a failed operation. The update pass therefore
// does not need every client to be reachable: a failure only skips that client
// until the next retry instead of aborting the whole program, and the client is
// reconnected (and re-authenticated) on the next attempt.
type lazyTorrentClient struct {
	name string
	new  func() (portforward.TorrentClient, error)

	mu     sync.Mutex
	client portforward.TorrentClient
}

func newLazyTorrentClient(name string, newClient func() (portforward.TorrentClient, error)) *lazyTorrentClient {
	return &lazyTorrentClient{name: name, new: newClient}
}

// Name identifies the client in log messages.
func (c *lazyTorrentClient) Name() string { return c.name }

// GetPort returns the client's listen port, connecting first if needed.
func (c *lazyTorrentClient) GetPort() (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	client, err := c.get()
	if err != nil {
		return 0, err
	}

	port, err := client.GetPort()
	if err != nil {
		c.client = nil
		return 0, err
	}
	return port, nil
}

// SetPort changes the client's listen port, connecting first if needed.
func (c *lazyTorrentClient) SetPort(port int) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	client, err := c.get()
	if err != nil {
		return err
	}

	if err := client.SetPort(port); err != nil {
		c.client = nil
		return err
	}
	return nil
}

// get returns the cached client, creating a new connection if there is none.
// The caller must hold c.mu.
func (c *lazyTorrentClient) get() (portforward.TorrentClient, error) {
	if c.client != nil {
		return c.client, nil
	}

	client, err := c.new()
	if err != nil {
		return nil, err
	}
	c.client = client
	return client, nil
}
