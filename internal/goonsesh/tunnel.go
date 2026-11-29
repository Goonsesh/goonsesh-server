package goonsesh

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/stashapp/stash/pkg/logger"
)

// The tunnel (Premium): this server dials OUT to goonsesh's relay and keeps the connection open, so
// the owner reaches the library on goonsesh.com from anywhere — no port forwarding, no router
// setting, no certificate here. goonsesh hands out the ticket for it in the heartbeat answer, only
// while the owner has Premium access; without one, nothing is dialled.
//
// Only the handler passed to RunTunnel answers on the tunnel: the goonsesh routes, never Stash's
// router. Every request still has to carry the owner's session token.

type tunnelInfo struct {
	URL       string `json:"url"`
	Ticket    string `json:"ticket"`
	ExpiresAt int64  `json:"expiresAt"`
}

const (
	tunnelDialTimeout = 20 * time.Second
	tunnelRetryMin    = 5 * time.Second
	tunnelRetryMax    = 2 * time.Minute
)

// setTunnel records what the latest heartbeat said. nil (no Premium, unpaired) closes an open tunnel.
func (a *Agent) setTunnel(info *tunnelInfo) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if info == nil || info.URL == "" || info.Ticket == "" {
		a.tunnel = nil
		if a.tunnelSession != nil {
			logger.Infof("[goonsesh] remote access ended (no Premium access, or unpaired)")
			a.tunnelSession.Close()
		}
		return
	}
	first := a.tunnel == nil
	a.tunnel = info
	if first {
		select {
		case a.tunnelWake <- struct{}{}:
		default:
		}
	}
}

func (a *Agent) currentTunnel() (*tunnelInfo, string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.tunnel == nil || a.state == nil {
		return nil, ""
	}
	info := *a.tunnel
	return &info, a.state.ServerID
}

// RunTunnel keeps the tunnel up while there is a ticket for it. Blocks until ctx is done.
func (a *Agent) RunTunnel(ctx context.Context, handler http.Handler) {
	backoff := tunnelRetryMin
	for ctx.Err() == nil {
		info, serverID := a.currentTunnel()
		if info == nil {
			select {
			case <-ctx.Done():
			case <-a.tunnelWake:
			case <-time.After(tunnelRetryMin):
			}
			continue
		}
		started := time.Now()
		err := a.serveTunnel(ctx, info, serverID, handler)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = tunnelRetryMin // it was up for a while: a drop, not a refusal
		}
		if err != nil {
			logger.Warnf("[goonsesh] remote access: %v — retrying in %s", err, backoff)
		}
		sleep(ctx, backoff)
		if backoff *= 2; backoff > tunnelRetryMax {
			backoff = tunnelRetryMax
		}
	}
}

func (a *Agent) serveTunnel(ctx context.Context, info *tunnelInfo, serverID string, handler http.Handler) error {
	dialCtx, cancelDial := context.WithTimeout(ctx, tunnelDialTimeout)
	c, resp, err := websocket.Dial(dialCtx, websocketURL(info.URL)+"/tunnel", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":     {"Bearer " + info.Ticket},
			"X-Goonsesh-Server": {serverID},
		},
	})
	cancelDial()
	if err != nil {
		if resp != nil {
			return fmt.Errorf("relay refused the connection (HTTP %d)", resp.StatusCode)
		}
		return fmt.Errorf("could not reach the relay: %w", err)
	}

	connCtx, stop := context.WithCancel(ctx)
	defer stop()
	conn := websocket.NetConn(connCtx, c, websocket.MessageBinary)
	cfg := yamux.DefaultConfig()
	cfg.MaxStreamWindowSize = 4 << 20
	cfg.LogOutput = logWriter{}
	session, err := yamux.Server(conn, cfg)
	if err != nil {
		conn.Close()
		return err
	}

	a.mu.Lock()
	a.tunnelSession, a.tunnelUp = session, true
	a.mu.Unlock()
	logger.Infof("[goonsesh] reachable from anywhere through %s", info.URL)

	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	err = srv.Serve(session) // returns when the session closes

	a.mu.Lock()
	if a.tunnelSession == session {
		a.tunnelSession, a.tunnelUp = nil, false
	}
	a.mu.Unlock()
	if errors.Is(err, yamux.ErrSessionShutdown) || errors.Is(err, http.ErrServerClosed) {
		return errors.New("connection to the relay closed")
	}
	return err
}

func websocketURL(base string) string {
	base = strings.TrimRight(base, "/")
	switch {
	case strings.HasPrefix(base, "https://"):
		return "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		return "ws://" + strings.TrimPrefix(base, "http://")
	}
	return base
}

// logWriter sends yamux's own log lines to Stash's log.
type logWriter struct{}

func (logWriter) Write(p []byte) (int, error) {
	logger.Debugf("[goonsesh] tunnel: %s", strings.TrimSpace(string(p)))
	return len(p), nil
}
