package sshclient

import (
	"net"
	"testing"

	"ssh-tunnel/internal/config"
)

func TestSelectBestEndpointRejectsUnreachableSingleHost(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen returned error: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	server := config.Server{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port}
	host, probes, err := SelectBestEndpoint(server)
	if err == nil {
		t.Fatalf("SelectBestEndpoint succeeded for closed address %s", addr)
	}
	if host != "" {
		t.Fatalf("host = %q, want no selected host", host)
	}
	if len(probes) != 1 || probes[0].Address != addr || probes[0].Err == nil {
		t.Fatalf("probes = %#v, want one failed TCP probe for %s", probes, addr)
	}
}

func TestSelectBestEndpointChoosesReachableCandidate(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen returned error: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	server := config.Server{Port: port, Hosts: []string{"127.0.0.2", "127.0.0.1"}}
	host, probes, err := SelectBestEndpoint(server)
	if err != nil {
		t.Fatalf("SelectBestEndpoint returned error: %v", err)
	}
	if host != "127.0.0.1" {
		t.Fatalf("host = %q, want 127.0.0.1; probes = %#v", host, probes)
	}
	if len(probes) != 2 {
		t.Fatalf("len(probes) = %d, want 2", len(probes))
	}
}
