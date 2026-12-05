package runner

import (
	"context"
	"errors"
	"log"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"ssh-tunnel/internal/config"
	"ssh-tunnel/internal/forward"
	"ssh-tunnel/internal/sshclient"
)

type SessionMonitor struct {
	mu     sync.RWMutex
	client *ssh.Client
}

func (m *SessionMonitor) setClient(client *ssh.Client) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.client = client
	m.mu.Unlock()
}

func (m *SessionMonitor) Check(timeout time.Duration) error {
	if m == nil {
		return errors.New("SSH session monitor is unavailable")
	}
	m.mu.RLock()
	client := m.client
	m.mu.RUnlock()
	if client == nil {
		return errors.New("SSH session is not connected")
	}
	if err := sshclient.Check(client, timeout); err != nil {
		_ = client.Close()
		return err
	}
	return nil
}

func Run(ctx context.Context, name string, server config.Server) error {
	return RunWithStats(ctx, name, server, nil)
}

func RunWithStats(ctx context.Context, name string, server config.Server, stats *forward.Stats) error {
	return RunWithMonitor(ctx, name, server, stats, nil)
}

func RunWithMonitor(ctx context.Context, name string, server config.Server, stats *forward.Stats, monitor *SessionMonitor) error {
	if server.Direct {
		return runDirect(ctx, server, stats)
	}
	attempt := 0
	delay := time.Duration(server.Reconnect.InitialDelaySeconds) * time.Second
	maxDelay := time.Duration(server.Reconnect.MaxDelaySeconds) * time.Second
	for {
		monitor.setClient(nil)
		client, err := sshclient.Connect(name, server)
		if err != nil {
			attempt++
			if !server.Reconnect.Enabled || (server.Reconnect.MaxRetries > 0 && attempt > server.Reconnect.MaxRetries) {
				return err
			}
			log.Printf("connect failed, retrying in %s: %v", delay, err)
			if !sleep(ctx, delay) {
				return ctx.Err()
			}
			delay = nextDelay(delay, maxDelay)
			continue
		}
		monitor.setClient(client)
		attempt = 0
		delay = time.Duration(server.Reconnect.InitialDelaySeconds) * time.Second
		sessionCtx, cancel := context.WithCancel(ctx)
		mgr := forward.NewWithStats(server.Forwards, stats)
		if err := mgr.ListenAll(); err != nil {
			cancel()
			_ = client.Close()
			return err
		}
		done := make(chan error, 2)
		if server.Keepalive.Enabled {
			go sshclient.StartKeepalive(sessionCtx.Done(), client, time.Duration(server.Keepalive.IntervalSeconds)*time.Second)
		}
		go func() { done <- mgr.Serve(sessionCtx, client) }()
		go func() { done <- client.Wait() }()
		err = <-done
		cancel()
		monitor.setClient(nil)
		mgr.Close()
		_ = client.Close()
		if ctx.Err() != nil {
			return nil
		}
		log.Printf("SSH session ended: %v", err)
		if !server.Reconnect.Enabled {
			return err
		}
		var targetDialErr *forward.TargetDialError
		if errors.As(err, &targetDialErr) {
			log.Printf("forward target dial failed; reconnecting SSH immediately: %v", targetDialErr)
			continue
		}
		log.Printf("reconnecting in %s", delay)
		if !sleep(ctx, delay) {
			return ctx.Err()
		}
		delay = nextDelay(delay, maxDelay)
	}
}

type disabledDialer struct{}

func (disabledDialer) Dial(string, string) (net.Conn, error) {
	return nil, errors.New("SSH dialer is unavailable for direct forwarding")
}

func runDirect(ctx context.Context, server config.Server, stats *forward.Stats) error {
	mgr := forward.NewWithStats(server.Forwards, stats)
	if err := mgr.ListenAll(); err != nil {
		return err
	}
	defer mgr.Close()
	return mgr.Serve(ctx, disabledDialer{})
}
func nextDelay(current, max time.Duration) time.Duration {
	current *= 2
	if current > max {
		return max
	}
	return current
}
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
