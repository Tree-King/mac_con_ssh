package runner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net"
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
