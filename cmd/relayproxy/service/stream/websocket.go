package stream

import (
	"context"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/notifier"
)

// WebsocketConnector is an interface to be able to mock websocket.Conn
type WebsocketConnector interface {
	WriteJSON(v any) error
}

// WebsocketService is the service interface that handle the websocket connections
// This service is able to broadcast a notification to all the open websockets
type WebsocketService interface {
	// Register is adding the connection to the list of open connection of the flagset.
	Register(c WebsocketConnector, flagsetName string)
	// Deregister is removing the connection from the list of open connection.
	Deregister(c WebsocketConnector)
	// BroadcastFlagChanges is sending the diff cache struct to the clients of the flagset.
	BroadcastFlagChanges(flagsetName string, diff notifier.DiffCache)
	// Close deregister all open connections.
	Close()
	// WaitForCleanup waits for all connections to be properly closed
	WaitForCleanup(timeout time.Duration) error
	// WriteTimeout is the time given to a client to accept a message.
	WriteTimeout() time.Duration
}

// NewWebsocketService is a constructor to create a new WebsocketService.
func NewWebsocketService(opts ...Option) WebsocketService {
	options := newOptions(opts...)
	return &websocketServiceImpl{
		clients:            map[WebsocketConnector]string{},
		mutex:              &sync.RWMutex{},
		closed:             make(chan struct{}),
		includeFlagDetails: options.includeFlagDetails,
		writeTimeout:       options.writeTimeout,
	}
}

// websocketServiceImpl is the implementation of the interface.
type websocketServiceImpl struct {
	// clients stores the flagset name of every open connection.
	clients            map[WebsocketConnector]string
	mutex              *sync.RWMutex
	closed             chan struct{}
	includeFlagDetails bool
	writeTimeout       time.Duration
}

// BroadcastFlagChanges is sending the diff to all the open connection of the flagset.
// The writes are made outside the lock, one goroutine per connection, so that a slow client
// delays neither the other clients nor the registration of connections.
func (w *websocketServiceImpl) BroadcastFlagChanges(flagsetName string, diff notifier.DiffCache) {
	payload := flagChangePayload(diff, w.includeFlagDetails)
	var wg sync.WaitGroup
	for _, c := range w.flagsetClients(flagsetName) {
		wg.Go(func() {
			if err := c.WriteJSON(payload); err != nil {
				w.Deregister(c)
			}
		})
	}
	wg.Wait()
}

// flagsetClients returns a copy of the open connections of the flagset.
func (w *websocketServiceImpl) flagsetClients(flagsetName string) []WebsocketConnector {
	w.mutex.RLock()
	defer w.mutex.RUnlock()
	clients := make([]WebsocketConnector, 0, len(w.clients))
	for c, clientFlagsetName := range w.clients {
		if clientFlagsetName == flagsetName {
			clients = append(clients, c)
		}
	}
	return clients
}

// Register is adding the connection to the list of open connection of the flagset.
func (w *websocketServiceImpl) Register(c WebsocketConnector, flagsetName string) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	w.clients[c] = flagsetName
}

// Deregister is removing the connection from the list of open connection.
func (w *websocketServiceImpl) Deregister(c WebsocketConnector) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	delete(w.clients, c)
}

// Close deregister all open connections.
func (w *websocketServiceImpl) Close() {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	for c := range w.clients {
		delete(w.clients, c)
	}
	close(w.closed)
}

// WaitForCleanup waits for all connections to be properly closed
func (w *websocketServiceImpl) WaitForCleanup(timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	select {
	case <-w.closed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WriteTimeout is the time given to a client to accept a message.
func (w *websocketServiceImpl) WriteTimeout() time.Duration {
	return w.writeTimeout
}
