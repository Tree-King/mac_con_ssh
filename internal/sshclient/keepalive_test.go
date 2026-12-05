package sshclient

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestDialSSHHandshakeTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen returned error: %v", err)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			accepted <- conn
		}
	}()

	start := time.Now()
	client, err := dialSSH(listener.Addr().String(), &ssh.ClientConfig{
		User:            "tunnel",
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         30 * time.Millisecond,
	})
	if client != nil {
		_ = client.Close()
	}
	if err == nil {
		t.Fatal("dialSSH succeeded against a server that never started the SSH handshake")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("handshake timeout took %s, want less than one second", elapsed)
	}
	select {
	case conn := <-accepted:
		_ = conn.Close()
	case <-time.After(time.Second):
		t.Fatal("test server did not accept the TCP connection")
	}
}

func TestStartKeepaliveTimeoutClosesClient(t *testing.T) {
	client, closePair := newUnresponsiveSSHPair(t)
	defer closePair()

	done := make(chan struct{})
	returned := make(chan struct{})
	go func() {
		startKeepalive(done, client, 5*time.Millisecond, 20*time.Millisecond)
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("keepalive did not return after the server stopped responding")
	}
	wait := make(chan error, 1)
	go func() { wait <- client.Wait() }()
	select {
	case <-wait:
	case <-time.After(time.Second):
		t.Fatal("keepalive timeout did not close the SSH client")
	}
}

func newUnresponsiveSSHPair(t *testing.T) (*ssh.Client, func()) {
	t.Helper()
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
	serverResult := make(chan error, 1)
	serverConnections := make(chan net.Conn, 1)
	go func() {
		serverConn, err := listener.Accept()
		if err != nil {
			serverResult <- err
			return
		}
		serverConnections <- serverConn
		_, _, _, err = ssh.NewServerConn(serverConn, serverConfig)
		serverResult <- err
	}()
	clientConn, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("Dial returned error: %v", err)
	}
	clientConnection, channels, requests, err := ssh.NewClientConn(clientConn, listener.Addr().String(), &ssh.ClientConfig{
		User:            "tunnel",
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         time.Second,
	})
	if err != nil {
		t.Fatalf("NewClientConn returned error: %v", err)
	}
	if err := <-serverResult; err != nil {
		t.Fatalf("NewServerConn returned error: %v", err)
	}
	client := ssh.NewClient(clientConnection, channels, requests)
	serverConn := <-serverConnections
	return client, func() {
		_ = client.Close()
		_ = serverConn.Close()
		_ = listener.Close()
	}
}
