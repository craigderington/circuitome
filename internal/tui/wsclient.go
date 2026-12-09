package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/circuitome/circuitome/pkg/graph"
)

// ControlSender dispatches TUI control messages to the Circuitome hub.
type ControlSender interface {
	SendControl(msg graph.ControlMessage) error
	Close() error
}

// WSClient connects to the Circuitome /ws endpoint as a TUI client.
type WSClient struct {
	conn   *websocket.Conn
	events chan graph.WSEnvelope

	writeMu   sync.Mutex
	closeOnce sync.Once
	done      chan struct{}
}

// DialWS opens a WebSocket connection to rawURL with `?client=tui` set.
func DialWS(ctx context.Context, rawURL string) (*WSClient, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse ws url: %w", err)
	}
	q := u.Query()
	q.Set("client", "tui")
	u.RawQuery = q.Encode()

	conn, _, err := websocket.DefaultDialer.DialContext(ctx, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("dial ws %s: %w", u.String(), err)
	}

	c := &WSClient{
		conn:   conn,
		events: make(chan graph.WSEnvelope, 64),
		done:   make(chan struct{}),
	}

	go c.readLoop()
	go func() {
		select {
		case <-ctx.Done():
			_ = c.Close()
		case <-c.done:
		}
	}()

	return c, nil
}

// Events returns the channel of incoming WebSocket envelopes.
// The channel is closed when the connection terminates.
func (c *WSClient) Events() <-chan graph.WSEnvelope {
	return c.events
}

// SendControl transmits a ControlMessage wrapped in a WSEnvelope.
func (c *WSClient) SendControl(msg graph.ControlMessage) error {
	payload, err := json.Marshal(graph.WSEnvelope{
		Type:    graph.WSMessageControl,
		Control: &msg,
	})
	if err != nil {
		return err
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	select {
	case <-c.done:
		return fmt.Errorf("websocket client closed")
	default:
	}

	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return c.conn.WriteMessage(websocket.TextMessage, payload)
}

// Close closes the underlying WebSocket connection and terminates the read loop.
func (c *WSClient) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.done)
		err = c.conn.Close()
	})
	return err
}

func (c *WSClient) readLoop() {
	defer func() {
		_ = c.Close()
		close(c.events)
	}()

	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var env graph.WSEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		select {
		case c.events <- env:
		case <-c.done:
			return
		}
	}
}
