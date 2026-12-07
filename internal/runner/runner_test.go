package runner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"ssh-tunnel/internal/config"
)

func TestRunReconnectsWhenSSHTransportEndsWithoutForwardTraffic(t *testing.T) {
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey returned error: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatalf("NewSignerFromKey returned error: %v", err)
	}
	serverConfig := &ssh.ServerConfig{NoClientAuth: true}
	serverConfig.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen returned error: %v", err)
	}
	defer listener.Close()
	connected := make(chan *ssh.ServerConn, 2)
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			serverConn, channels, requests, err := ssh.NewServerConn(raw, serverConfig)
			if err != nil {
				_ = raw.Close()
				continue
			}
			go ssh.DiscardRequests(requests)
			go func() {
				for channel := range channels {
					_ = channel.Reject(ssh.Prohibited, "no channels in reconnect test")
				}
			}()
			connected <- serverConn
		}
	}()

	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort returned error: %v", err)
	}
	var port int
	if _, err := fmt.Sscanf(portText, "%d", &port); err != nil {
		t.Fatalf("parse port: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runResult := make(chan error, 1)
	go func() {
		runResult <- Run(ctx, "reconnect-test", config.Server{
			Host:     host,
			Port:     port,
			Username: "tunnel",
			Auth: config.Auth{
				Type:     "password_totp",
				Password: "test-only",
			},
			Reconnect: config.Reconnect{Enabled: true},
		})
	}()

	first := awaitServerConnection(t, connected)
	_ = first.Close()
	second := awaitServerConnection(t, connected)
	cancel()
	_ = second.Close()
	select {
	case err := <-runResult:
		if err != nil {
			t.Fatalf("Run returned error after cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after cancellation")
	}
}

func TestSSHThroughDirectTargetsSurvivesTransientOutage(t *testing.T) {
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey returned error: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatalf("NewSignerFromKey returned error: %v", err)
	}
	serverConfig := &ssh.ServerConfig{NoClientAuth: true}
	serverConfig.AddHostKey(signer)
	sshListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen returned error: %v", err)
	}
	defer sshListener.Close()
	connected := make(chan *ssh.ServerConn, 4)
	go func() {
		for {
			raw, err := sshListener.Accept()
			if err != nil {
				return
			}
			serverConn, channels, requests, err := ssh.NewServerConn(raw, serverConfig)
			if err != nil {
				_ = raw.Close()
				continue
			}
			go ssh.DiscardRequests(requests)
			go func() {
				for channel := range channels {
					_ = channel.Reject(ssh.Prohibited, "no channels in direct target test")
				}
			}()
			connected <- serverConn
		}
	}()

	linkA := newFlakyTCPProxy(t, sshListener.Addr().String())
	defer linkA.setUp(false)
	linkB := newFlakyTCPProxy(t, sshListener.Addr().String())
	defer linkB.setUp(false)
	linkB.setUp(false)

	directHost, directPort := unusedTCPAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	directResult := make(chan error, 1)
	go func() {
		directResult <- Run(ctx, "direct-upstream", config.Server{
			Direct: true,
			Forwards: []config.Forward{{
				Name:      "ssh-upstream",
				LocalHost: directHost,
				LocalPort: directPort,
				DirectTargets: []config.ForwardTarget{
					addressTarget(t, linkA.addr),
					addressTarget(t, linkB.addr),
				},
			}},
		})
	}()
	directAddr := net.JoinHostPort(directHost, fmt.Sprint(directPort))
	waitForTCP(t, directAddr)

	go func() {
		_ = Run(ctx, "ssh-over-direct", config.Server{
			Host:     directHost,
			Port:     directPort,
			Username: "tunnel",
			Auth: config.Auth{
				Type:     "password_totp",
				Password: "test-only",
			},
			Reconnect: config.Reconnect{
				Enabled:             true,
				InitialDelaySeconds: 1,
				MaxDelaySeconds:     1,
			},
		})
	}()
	first := awaitServerConnection(t, connected)

	linkA.setUp(false)
	if _, _, err := first.SendRequest("still-connected", true, nil); err != nil {
		t.Fatalf("established SSH connection broke when new dials became unavailable: %v", err)
	}
	probe, err := net.DialTimeout("tcp", directAddr, time.Second)
	if err != nil {
		t.Fatalf("direct listener stopped before the transient outage: %v", err)
	}
	if err := probe.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline returned error: %v", err)
	}
	if _, err := probe.Read(make([]byte, 1)); err == nil {
		t.Fatal("direct connection unexpectedly received data while all targets were down")
	}
	_ = probe.Close()

	linkB.setUp(true)
	_ = first.Close()
	second := awaitServerConnection(t, connected)
	cancel()
	_ = second.Close()
	select {
	case err := <-directResult:
		if err != nil {
			t.Fatalf("direct Run returned error after cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("direct Run did not stop after cancellation")
	}
}

func awaitServerConnection(t *testing.T, connected <-chan *ssh.ServerConn) *ssh.ServerConn {
	t.Helper()
	select {
	case conn := <-connected:
		return conn
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSH connection")
		return nil
	}
}

type flakyTCPProxy struct {
	t      *testing.T
	addr   string
	target string

	mu sync.Mutex
	ln net.Listener
	up bool
}

func newFlakyTCPProxy(t *testing.T, target string) *flakyTCPProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen returned error: %v", err)
	}
	p := &flakyTCPProxy{t: t, addr: ln.Addr().String(), target: target, ln: ln, up: true}
	go p.serve(ln)
	return p
}

func (p *flakyTCPProxy) setUp(up bool) {
	p.t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.up == up {
		return
	}
	if !up {
		_ = p.ln.Close()
		p.ln = nil
		p.up = false
		return
	}
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		p.t.Fatalf("Listen returned error: %v", err)
	}
	p.ln = ln
	p.up = true
	go p.serve(ln)
}

func (p *flakyTCPProxy) serve(ln net.Listener) {
	for {
		local, err := ln.Accept()
		if err != nil {
			return
		}
		remote, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = local.Close()
			continue
		}
		go func() {
			defer local.Close()
			defer remote.Close()
			done := make(chan struct{}, 2)
			go func() {
				_, _ = io.Copy(local, remote)
				done <- struct{}{}
			}()
			go func() {
				_, _ = io.Copy(remote, local)
				done <- struct{}{}
			}()
			<-done
		}()
	}
}

func unusedTCPAddress(t *testing.T) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen returned error: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("SplitHostPort returned error: %v", err)
	}
	var port int
	if _, err := fmt.Sscanf(portText, "%d", &port); err != nil {
		t.Fatalf("parse port: %v", err)
	}
	return host, port
}

func addressTarget(t *testing.T, addr string) config.ForwardTarget {
	t.Helper()
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("SplitHostPort returned error: %v", err)
	}
	var port int
	if _, err := fmt.Sscanf(portText, "%d", &port); err != nil {
		t.Fatalf("parse port: %v", err)
	}
	return config.ForwardTarget{Host: host, Port: port}
}

func waitForTCP(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for TCP listener %s: %v", addr, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
